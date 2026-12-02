package storage

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
)

// Previous three-query selection path, retained only as a regression oracle.
func legacyCalendarLinks(ctx context.Context, s *Store, objectID, userID string) ([]CalendarAttachmentLink, error) {
	if len(s.calendarLinkKey) == 0 {
		return nil, nil
	}
	obj, e := s.GetCalendarObjectByID(ctx, objectID)
	if e != nil {
		return nil, e
	}
	if _, e = s.GetCalendarByID(ctx, userID, obj.CalendarID); e != nil {
		return nil, e
	}
	var id string
	e = s.db.QueryRowContext(ctx, s.rebind(`SELECT id FROM calendar_invites WHERE calendar_object_id=? AND attendee_user_id=? AND event_uid=? AND partstat IN ('NEEDS-ACTION','ACCEPTED','TENTATIVE') ORDER BY id LIMIT 1`), objectID, userID, obj.UID).Scan(&id)
	if e == sql.ErrNoRows {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	inv, e := s.GetCalendarInvite(ctx, id)
	if e != nil {
		return nil, e
	}
	files, e := s.ListCalendarEventAttachments(ctx, objectID)
	if e != nil {
		return nil, e
	}
	var links []CalendarAttachmentLink
	for _, file := range files {
		if _, e = s.calendarInviteFile(ctx, inv, file.ID); e != nil {
			if e == ErrNotFound {
				continue
			}
			return nil, e
		}
		if link := s.calendarDownloadURL(inv, file, obj.DTEnd); link != "" {
			links = append(links, CalendarAttachmentLink{file, link})
		}
	}
	return links, nil
}

func TestCalendarAttachmentLinkProjectionPreservesAuthorizationAndURLs(t *testing.T) {
	f := newBookingFixture(t)
	ctx := context.Background()
	guest := meetingUser(t, f, "link-guest")
	stranger := meetingUser(t, f, "link-stranger")
	obj := meetingWithParticipant(t, f, guest.Email)
	file, e := f.s.CreateCalendarAttachment(ctx, &CalendarAttachment{CalendarObjectID: obj.ID, UserID: f.user.ID, Filename: "Plan.pdf", ContentType: "application/pdf", StoragePath: "synthetic.pdf", Size: 100})
	if e != nil {
		t.Fatal(e)
	}
	if e = f.s.SetCalendarAttachmentLinks("https://mail.example.test", bytes.Repeat([]byte{9}, 32)); e != nil {
		t.Fatal(e)
	}
	invites, e := f.s.ListCalendarInvitesForUser(ctx, guest.ID, false)
	if e != nil || len(invites) != 1 {
		t.Fatalf("missing invitation fixture: %v", e)
	}
	copyID := invites[0].CalendarObjectID
	compare := func(object, user string) []CalendarAttachmentLink {
		t.Helper()
		want, old := legacyCalendarLinks(ctx, f.s, object, user)
		got, current := f.s.CalendarAttachmentLinks(ctx, object, user)
		if !reflect.DeepEqual(got, want) || !errors.Is(current, old) {
			t.Fatalf("object=%s user=%s: new %v/%v old %v/%v", object, user, got, current, want, old)
		}
		return got
	}
	if links := compare(copyID, guest.ID); len(links) != 1 {
		t.Fatalf("guest lost file: %v", links)
	}
	compare(obj.ID, f.user.ID)
	compare(copyID, f.user.ID)
	compare(obj.ID, guest.ID)
	compare(copyID, stranger.ID)
	compare("missing", guest.ID)
	for _, state := range []string{"ACCEPTED", "TENTATIVE", "DECLINED", "NEEDS-ACTION"} {
		if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`UPDATE calendar_invites SET partstat=? WHERE id=?`), state, invites[0].ID); e != nil {
			t.Fatal(e)
		}
		compare(copyID, guest.ID)
	}
	if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`UPDATE calendar_invites SET event_uid=? WHERE id=?`), "forged-uid", invites[0].ID); e != nil {
		t.Fatal(e)
	}
	if links := compare(copyID, guest.ID); len(links) != 0 {
		t.Fatal("wrong UID granted links")
	}
	if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`UPDATE calendar_invites SET event_uid=? WHERE id=?`), obj.UID, invites[0].ID); e != nil {
		t.Fatal(e)
	}
	if e = f.s.DeleteCalendarAttachment(ctx, file.ID); e != nil {
		t.Fatal(e)
	}
	compare(copyID, guest.ID)
	copy, e := f.s.GetCalendarObjectByID(ctx, copyID)
	if e != nil {
		t.Fatal(e)
	}
	if e = f.s.DeleteCalendarObject(ctx, copy.CalendarID, copy.HrefName); e != nil {
		t.Fatal(e)
	}
	compare(copyID, guest.ID)
}
