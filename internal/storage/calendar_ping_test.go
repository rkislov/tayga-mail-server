package storage

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestCalendarPingRevisionsCoverCommittedDependencies(t *testing.T) {
	f := newBookingFixture(t)
	ctx := context.Background()
	guest := meetingUser(t, f, "revision-guest")
	original := meetingWithParticipant(t, f, guest.Email)
	invites, e := f.s.ListCalendarInvitesForUser(ctx, guest.ID, false)
	if e != nil || len(invites) != 1 {
		t.Fatal(e)
	}
	copy, e := f.s.GetCalendarObjectByID(ctx, invites[0].CalendarObjectID)
	if e != nil {
		t.Fatal(e)
	}
	read := func(user, cal string) string {
		t.Helper()
		s, e := f.s.CalendarPingRevision(ctx, user, cal)
		if e != nil || s == "" {
			t.Fatal("missing token", e)
		}
		return s
	}
	own := func() string { return read(f.user.ID, original.CalendarID) }
	shared := func() string { return read(guest.ID, copy.CalendarID) }
	change := func(name, query string, args ...any) {
		t.Helper()
		before, guestBefore := own(), shared()
		if _, e := f.s.db.ExecContext(ctx, f.s.rebind(query), args...); e != nil {
			t.Fatal(name, e)
		}
		if shared() == guestBefore {
			t.Fatal("untracked guest dependency", name)
		}
		if name != "invite RSVP" && name != "invitation mapping" && own() == before {
			t.Fatal("untracked owner dependency", name)
		}
	}
	change("data without etag/ctag", `UPDATE calendar_objects SET data=data || ? WHERE id=?`, "\r\n", original.ID)
	change("UID", `UPDATE calendar_objects SET uid=? WHERE id=?`, "changed-uid", original.ID)
	change("restore UID", `UPDATE calendar_objects SET uid=? WHERE id=?`, original.UID, original.ID)
	change("invite RSVP", `UPDATE calendar_invites SET partstat=? WHERE id=?`, "DECLINED", invites[0].ID)
	change("identity", `UPDATE users SET email=? WHERE id=?`, "renamed@example.com", f.user.ID)
	change("restore identity", `UPDATE users SET email=? WHERE id=?`, f.user.Email, f.user.ID)
	before, guestBefore := own(), shared()
	file, e := f.s.CreateCalendarAttachment(ctx, &CalendarAttachment{CalendarObjectID: original.ID, UserID: f.user.ID, Filename: "Private.pdf", StoragePath: "synthetic.pdf", Size: 100})
	if e != nil {
		t.Fatal(e)
	}
	if own() == before || shared() == guestBefore {
		t.Fatal("attachment insert was missed")
	}
	change("attachment rename", `UPDATE calendar_attachments SET filename=? WHERE id=?`, "Renamed.pdf", file.ID)
	before, guestBefore = own(), shared()
	if e = f.s.DeleteCalendarAttachment(ctx, file.ID); e != nil {
		t.Fatal(e)
	}
	if own() == before || shared() == guestBefore {
		t.Fatal("attachment delete was missed")
	}
	// Failed/rolled-back writes cannot publish a token change.
	before, guestBefore = own(), shared()
	tx, e := f.s.db.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tx.ExecContext(ctx, f.s.rebind(`UPDATE calendar_objects SET data=data || ? WHERE id=?`), "rollback", original.ID); e != nil {
		tx.Rollback()
		t.Fatal(e)
	}
	if e = tx.Rollback(); e != nil {
		t.Fatal(e)
	}
	if own() != before || shared() != guestBefore {
		t.Fatal("rollback published an invalidation")
	}
	if _, e = f.s.CalendarPingRevision(ctx, guest.ID, original.CalendarID); e != ErrNotFound {
		t.Fatal("ownership bypass", e)
	}
	if _, e = f.s.CalendarPingRevision(ctx, f.user.ID, "missing"); e != ErrNotFound {
		t.Fatal("missing calendar accepted", e)
	}
	// Display names do not affect event projection and must not wake every Ping.
	before, guestBefore = own(), shared()
	if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`UPDATE users SET display_name=? WHERE id=?`), "Updated", f.user.ID); e != nil {
		t.Fatal(e)
	}
	if own() != before || shared() != guestBefore {
		t.Fatal("unrelated identity field invalidated calendar")
	}
	// A copied row's data and even the invitation object-ID mapping are covered.
	guestBefore = shared()
	if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`UPDATE calendar_objects SET data=data || ? WHERE id=?`), "\r\n", copy.ID); e != nil {
		t.Fatal(e)
	}
	if shared() == guestBefore {
		t.Fatal("recipient edit missed")
	}
	change("invitation mapping", `UPDATE calendar_invites SET calendar_object_id=? WHERE id=?`, "missing", invites[0].ID)
	if f.s.dialect == DialectPostgres {
		before, guestBefore = own(), shared()
		if _, e = f.s.db.ExecContext(ctx, `TRUNCATE calendar_attachments`); e != nil {
			t.Fatal(e)
		}
		if own() == before || shared() == guestBefore {
			t.Fatal("TRUNCATE missed")
		}
	}
}

func TestCalendarPingRevisionsMoveDeleteAndUnrelatedWrites(t *testing.T) {
	f := newBookingFixture(t)
	ctx := context.Background()
	other, e := f.s.EnsureCalendar(ctx, f.user.ID, "other", "Other")
	if e != nil {
		t.Fatal(e)
	}
	obj, e := f.s.UpsertCalendarObject(ctx, &CalendarObject{CalendarID: f.cal.ID, UID: "revision", HrefName: "revision.ics", Component: "VEVENT", Data: "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:revision\r\nDTSTART:20261210T100000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"})
	if e != nil {
		t.Fatal(e)
	}
	read := func(id string) string {
		t.Helper()
		r, e := f.s.CalendarPingRevision(ctx, f.user.ID, id)
		if e != nil || r == "" {
			t.Fatal(e)
		}
		return r
	}
	before, otherBefore := read(f.cal.ID), read(other.ID)
	if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`UPDATE calendar_objects SET data=data || ? WHERE id=?`), "\r\n", obj.ID); e != nil {
		t.Fatal(e)
	}
	if read(f.cal.ID) == before || read(other.ID) != otherBefore {
		t.Fatal("ordinary calendar write invalidated unrelated calendar")
	}
	before = read(f.cal.ID)
	if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`UPDATE calendar_objects SET calendar_id=? WHERE id=?`), other.ID, obj.ID); e != nil {
		t.Fatal(e)
	}
	if read(f.cal.ID) == before || read(other.ID) == otherBefore {
		t.Fatal("move did not invalidate both collections")
	}
	before = read(other.ID)
	if e = f.s.DeleteCalendarObject(ctx, other.ID, obj.HrefName); e != nil {
		t.Fatal(e)
	}
	if read(other.ID) == before {
		t.Fatal("object delete missed")
	}
	before = read(other.ID)
	if e = f.s.DeleteCalendar(ctx, f.user.ID, other.Name); e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`INSERT INTO calendars(id,user_id,name,display_name,ctag) VALUES (?,?,?,?,?)`), other.ID, f.user.ID, other.Name, other.DisplayName, "same-id"); e != nil {
		t.Fatal(e)
	}
	if read(other.ID) == before {
		t.Fatal("calendar ID reuse accepted stale proof")
	}
	t.Log(fmt.Sprintf("dialect %v revision coverage passed", f.s.dialect))
}

func TestCalendarPingGraphABAAcrossSourceCalendars(t *testing.T) {
	f := newBookingFixture(t)
	ctx := context.Background()
	guest := meetingUser(t, f, "aba-guest")
	original := meetingWithParticipant(t, f, guest.Email)
	invites, e := f.s.ListCalendarInvitesForUser(ctx, guest.ID, false)
	if e != nil || len(invites) != 1 {
		t.Fatal(e)
	}
	copy, e := f.s.GetCalendarObjectByID(ctx, invites[0].CalendarObjectID)
	if e != nil {
		t.Fatal(e)
	}
	second, e := f.s.EnsureCalendar(ctx, f.user.ID, "second-source", "Second")
	if e != nil {
		t.Fatal(e)
	}
	before, e := f.s.CalendarPingRevision(ctx, guest.ID, copy.CalendarID)
	if e != nil {
		t.Fatal(e)
	}
	sourceID := NewID()
	if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`INSERT INTO calendar_objects(id,calendar_id,uid,href_name,etag,data,size,component,dtstart,dtend) SELECT ?,?,uid,'second.ics',etag,data,size,component,dtstart,dtend FROM calendar_objects WHERE id=?`), sourceID, second.ID, original.ID); e != nil {
		t.Fatal(e)
	}
	during, e := f.s.CalendarPingRevision(ctx, guest.ID, copy.CalendarID)
	if e != nil || during == before {
		t.Fatal("new source not discovered", e)
	}
	if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`DELETE FROM calendar_objects WHERE id=?`), sourceID); e != nil {
		t.Fatal(e)
	}
	after, e := f.s.CalendarPingRevision(ctx, guest.ID, copy.CalendarID)
	if e != nil || after == before || after == during {
		t.Fatal("transient dependency graph reused old token", e)
	}
	// A mapping can leave and return without touching either event's data.
	before = after
	if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`UPDATE calendar_invites SET calendar_object_id='missing' WHERE id=?`), invites[0].ID); e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`UPDATE calendar_invites SET calendar_object_id=? WHERE id=?`), copy.ID, invites[0].ID); e != nil {
		t.Fatal(e)
	}
	after, e = f.s.CalendarPingRevision(ctx, guest.ID, copy.CalendarID)
	if e != nil || after == before {
		t.Fatal("invitation graph ABA missed", e)
	}
	if f.s.dialect == DialectPostgres {
		// Qualified writes from another search_path must update this schema's tokens.
		var schema string
		if e = f.s.db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); e != nil {
			t.Fatal(e)
		}
		before = after
		qualified, e := f.s.db.BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = qualified.ExecContext(ctx, `CREATE TEMP TABLE calendar_ping_revisions(id TEXT PRIMARY KEY,generation TEXT,revision BIGINT) ON COMMIT DROP`); e != nil {
			qualified.Rollback()
			t.Fatal(e)
		}
		if _, e = qualified.ExecContext(ctx, `SET LOCAL search_path=pg_catalog`); e != nil {
			qualified.Rollback()
			t.Fatal(e)
		}
		if _, e = qualified.ExecContext(ctx, fmt.Sprintf(`UPDATE %q.calendar_objects SET data=data || $1 WHERE id=$2`, schema), "\r\n", original.ID); e != nil {
			qualified.Rollback()
			t.Fatal(e)
		}
		var shadowRows int
		if e = qualified.QueryRowContext(ctx, `SELECT count(*) FROM pg_temp.calendar_ping_revisions`).Scan(&shadowRows); e != nil || shadowRows != 0 {
			qualified.Rollback()
			t.Fatal("trigger used temporary shadow table", shadowRows, e)
		}
		if e = qualified.Commit(); e != nil {
			t.Fatal(e)
		}
		after, e = f.s.CalendarPingRevision(ctx, guest.ID, copy.CalendarID)
		if e != nil || after == before {
			t.Fatal("qualified write invalidated wrong schema", e)
		}
		before = after
		tx, e := f.s.db.BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = tx.ExecContext(ctx, f.s.rebind(`UPDATE calendar_objects SET data=data || ? WHERE id=?`), "\r\n", original.ID); e != nil {
			tx.Rollback()
			t.Fatal(e)
		}
		uncommitted, e := f.s.CalendarPingRevision(ctx, guest.ID, copy.CalendarID)
		if e != nil || uncommitted != before {
			tx.Rollback()
			t.Fatal("uncommitted invalidation visible", e)
		}
		if e = tx.Commit(); e != nil {
			t.Fatal(e)
		}
		after, e = f.s.CalendarPingRevision(ctx, guest.ID, copy.CalendarID)
		if e != nil || after == before {
			t.Fatal("committed invalidation missed", e)
		}
	}
}

func TestCalendarPingConcurrentSharedWriters(t *testing.T) {
	f := newBookingFixture(t)
	if f.s.dialect != DialectPostgres {
		t.Skip("PostgreSQL row-lock ordering")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	guest := meetingUser(t, f, "concurrent-guest")
	original := meetingWithParticipant(t, f, guest.Email)
	invites, e := f.s.ListCalendarInvitesForUser(ctx, guest.ID, false)
	if e != nil || len(invites) != 1 {
		t.Fatal(e)
	}
	results := make(chan error, 3)
	go func() {
		for n := 0; n < 8; n++ {
			file, e := f.s.CreateCalendarAttachment(ctx, &CalendarAttachment{CalendarObjectID: original.ID, UserID: f.user.ID, Filename: "Concurrent.pdf", StoragePath: "synthetic.pdf", Size: 100})
			if e != nil {
				results <- e
				return
			}
			if e = f.s.DeleteCalendarAttachment(ctx, file.ID); e != nil {
				results <- e
				return
			}
		}
		results <- nil
	}()
	go func() {
		for n := 0; n < 8; n++ {
			obj, e := f.s.GetCalendarObjectByID(ctx, original.ID)
			if e != nil {
				results <- e
				return
			}
			obj.Data += "\r\n"
			if _, e = f.s.UpsertCalendarObject(ctx, obj); e != nil {
				results <- e
				return
			}
		}
		results <- nil
	}()
	go func() {
		for n := 0; n < 8; n++ {
			if e := f.s.UpdateCalendarInvitePartStat(ctx, invites[0].ID, "TENTATIVE", nil, nil); e != nil {
				results <- e
				return
			}
		}
		results <- nil
	}()
	for n := 0; n < 3; n++ {
		if e := <-results; e != nil {
			t.Error(e)
		}
	}
}
