package storage

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func TestCalendarAttachmentBatchChunksOwnershipAndFreshness(t *testing.T) {
	f := newBookingFixture(t)
	ctx := context.Background()
	var ids []string
	for i := 0; i < 1003; i++ {
		uid := fmt.Sprintf("batch-%d", i)
		obj, e := f.s.UpsertCalendarObject(ctx, &CalendarObject{CalendarID: f.cal.ID, UID: uid, HrefName: uid + ".ics", Component: "VEVENT", Data: "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:" + uid + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"})
		if e != nil {
			t.Fatal(e)
		}
		ids = append(ids, obj.ID)
	}
	var files []*CalendarAttachment
	for _, i := range []int{0, 500, 1002} {
		for _, name := range []string{"z.txt", "a.txt"} {
			file, e := f.s.CreateCalendarAttachment(ctx, &CalendarAttachment{CalendarObjectID: ids[i], UserID: f.user.ID, Filename: name, StoragePath: "synthetic", Size: 2})
			if e != nil {
				t.Fatal(e)
			}
			files = append(files, file)
		}
	}
	check := func(include bool) {
		t.Helper()
		got, e := f.s.ReadCalendarAttachmentBatch(ctx, f.user.ID, append(append([]string{}, ids...), ids[0], "missing"), include)
		if e != nil || len(got) != len(ids) {
			t.Fatalf("batch lost objects: %d %v", len(got), e)
		}
		for _, id := range ids {
			v, ok := got[id]
			if !ok || v.Individual {
				t.Fatal("wrong classification", id)
			}
			if !include {
				if len(v.Files) != 0 {
					t.Fatal("old protocol loaded files")
				}
				continue
			}
			files, e := f.s.ListCalendarEventAttachments(ctx, id)
			var want []CalendarAttachmentMetadata
			for _, file := range files {
				want = append(want, CalendarAttachmentMetadata{ID: file.ID, Filename: file.Filename, ContentType: file.ContentType, Size: file.Size})
			}
			if e != nil || !reflect.DeepEqual(v.Files, want) {
				t.Fatalf("files differ %s: %v", id, e)
			}
		}
	}
	check(true)
	check(false)
	stranger := meetingUser(t, f, "stranger")
	got, e := f.s.ReadCalendarAttachmentBatch(ctx, stranger.ID, ids, true)
	if e != nil || len(got) != 0 {
		t.Fatal("foreign files exposed", e)
	}
	if e = f.s.DeleteCalendarAttachment(ctx, files[0].ID); e != nil {
		t.Fatal(e)
	}
	check(true)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, e = f.s.ReadCalendarAttachmentBatch(cancelled, f.user.ID, ids, true); !errors.Is(e, context.Canceled) {
		t.Fatal("cancellation ignored", e)
	}
	if got, e = f.s.ReadCalendarAttachmentBatch(ctx, f.user.ID, nil, true); e != nil || len(got) != 0 {
		t.Fatal(got, e)
	}
}

func TestCalendarAttachmentBatchKeepsInvitationChecks(t *testing.T) {
	f := newBookingFixture(t)
	ctx := context.Background()
	guest := meetingUser(t, f, "batch-guest")
	obj := meetingWithParticipant(t, f, guest.Email)
	invites, e := f.s.ListCalendarInvitesForUser(ctx, guest.ID, false)
	if e != nil || len(invites) != 1 {
		t.Fatal("invite fixture", e)
	}
	id := invites[0].CalendarObjectID
	for _, state := range []string{"NEEDS-ACTION", "ACCEPTED", "TENTATIVE", "DECLINED"} {
		if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`UPDATE calendar_invites SET partstat=? WHERE id=?`), state, invites[0].ID); e != nil {
			t.Fatal(e)
		}
		got, e := f.s.ReadCalendarAttachmentBatch(ctx, guest.ID, []string{id, obj.ID}, true)
		if e != nil || len(got) != 1 || got[id].Individual != (state != "DECLINED") {
			t.Fatal("classification bypassed ownership/status", state, got, e)
		}
	}
	if _, e = f.s.db.ExecContext(ctx, f.s.rebind(`UPDATE calendar_invites SET partstat=?,event_uid=? WHERE id=?`), "ACCEPTED", "forged", invites[0].ID); e != nil {
		t.Fatal(e)
	}
	got, e := f.s.ReadCalendarAttachmentBatch(ctx, guest.ID, []string{id}, true)
	if e != nil || got[id].Individual {
		t.Fatal("forged UID accepted", got, e)
	}
}
