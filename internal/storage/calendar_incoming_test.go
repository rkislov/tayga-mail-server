// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/calutil"
)

func externalRequest(method string, seq int, start string, extra string) []byte {
	dates := ""
	if start != "" {
		dates = "DTSTART:" + start + "\r\nDURATION:PT1H\r\n"
	}
	return []byte(fmt.Sprintf("From: Organizer <guest@outside.example>\r\nTo: owner@example.com\r\nMIME-Version: 1.0\r\nContent-Type: text/calendar; charset=utf-8; method=%s\r\n\r\nBEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Test//EN\r\nMETHOD:%s\r\nBEGIN:VEVENT\r\nUID:external-1\r\nSUMMARY:Team\r\nDTSTAMP:20261001T120000Z\r\nSEQUENCE:%d\r\nORGANIZER:mailto:guest@outside.example\r\nATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:owner@example.com\r\nATTENDEE:mailto:other@outside.example\r\n%s%sEND:VEVENT\r\nEND:VCALENDAR\r\n", method, method, seq, dates, extra))
}

func TestExternalInviteLifecycle(t *testing.T) {
	f := newBookingFixture(t)
	ctx, s, u := t.Context(), f.s, f.user
	apply := func(msg []byte, want bool) {
		t.Helper()
		ok, err := s.ImportCalendarMail(ctx, u.ID, msg)
		if err != nil || ok != want {
			t.Fatalf("import %t want %t error %v", ok, want, err)
		}
	}
	get := func() (*CalendarInvite, *CalendarObject) {
		t.Helper()
		invites, err := s.ListCalendarInvitesForUser(ctx, u.ID, false)
		if err != nil || len(invites) != 1 {
			t.Fatal("invites", len(invites), err)
		}
		objects, e := s.ListCalendarObjects(ctx, f.cal.ID)
		if e != nil || len(objects) != 1 || objects[0].ID != invites[0].CalendarObjectID {
			t.Fatal("objects", len(objects), e)
		}
		return invites[0], objects[0]
	}
	first := externalRequest("REQUEST", 1, "20261022T120000Z", "BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT5M\r\nEND:VALARM\r\n")
	apply(first, true)
	apply(first, false)
	inv, obj := get()
	if inv.PartStat != "NEEDS-ACTION" || inv.OrganizerUserID != "" || obj.DTEnd == nil || strings.Contains(obj.Data, "VALARM") || calendarJobCount(t, s) != 0 {
		t.Fatal(inv, obj.Data)
	}
	if _, err := s.ReplyCalendarInvite(ctx, "stranger", inv.ID, "ACCEPTED", nil, nil, obj.ETag); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	remove := failCalendarWrite(t, s, "calendar_deliveries", "INSERT", "")
	if _, err := s.ReplyCalendarInvite(ctx, u.ID, inv.ID, "ACCEPTED", nil, nil, obj.ETag); err == nil {
		t.Fatal("queue failure was ignored")
	}
	remove()
	if i, o := get(); i.PartStat != "NEEDS-ACTION" || o.ETag != obj.ETag {
		t.Fatal("partial reply")
	}
	for _, status := range []string{"ACCEPTED", "TENTATIVE", "DECLINED"} {
		_, o := get()
		if _, err := s.ReplyCalendarInvite(ctx, u.ID, inv.ID, status, nil, nil, o.ETag, "response"); err != nil {
			t.Fatal(err)
		}
		apply(first, false)
		i, after := get()
		if i.PartStat != status || after.ETag == o.ETag {
			t.Fatal(i.PartStat)
		}
		if _, err := s.ReplyCalendarInvite(ctx, u.ID, inv.ID, status, nil, nil, after.ETag); err != nil {
			t.Fatal(err)
		}
		job, e := s.ClaimCalendarDelivery(ctx)
		if e != nil || job.Recipient != "guest@outside.example" || job.Sender != u.Email || job.RecipientUserID != "" {
			t.Fatal(e)
		}
		if !strings.Contains(string(job.Data), "method=REPLY") || strings.Contains(string(job.Data), "other@outside.example") {
			t.Fatal("unexpected reply envelope")
		}
		if err := s.CommitCalendarDelivery(ctx, job, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.CompleteCalendarDelivery(ctx, job); err != nil {
			t.Fatal(err)
		}
		if _, e = s.ClaimCalendarDelivery(ctx); !errors.Is(e, ErrNotFound) {
			t.Fatalf("duplicate reply %v", e)
		}
	}
	moved := externalRequest("REQUEST", 2, "20261023T140000Z", "")
	apply(moved, true)
	apply(first, false)
	apply(moved, false)
	i, o := get()
	if i.ID != inv.ID || o.ID != obj.ID || o.DTStart.UTC().Hour() != 14 || i.PartStat != "NEEDS-ACTION" {
		t.Fatal("reschedule", i, o.DTStart)
	}
	if _, err := s.ReplyCalendarInvite(ctx, u.ID, i.ID, "ACCEPTED", nil, nil, obj.ETag); !errors.Is(err, ErrCalendarConflict) {
		t.Fatal(err)
	}
	cancel := externalRequest("CANCEL", 2, "", "")
	apply(cancel, true)
	apply(cancel, false)
	apply(moved, false)
	i, o = get()
	if !strings.Contains(o.Data, "STATUS:CANCELLED") || i.PartStat != "CANCELLED" {
		t.Fatal(i, o.Data)
	}
	if _, err := s.RespondCalendarInvite(ctx, u.ID, i.ID, "ACCEPTED", o.ETag, true, ""); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if busy, e := s.FreeBusyForUser(ctx, u.ID, o.DTStart.Add(-time.Hour), o.DTEnd.Add(time.Hour)); e != nil || len(busy) > 0 {
		t.Fatal(busy, e)
	}
}

func TestExternalInviteInboxAtomicityAndRetransmission(t *testing.T) {
	f := newBookingFixture(t)
	ctx, s, u := t.Context(), f.s, f.user
	raw := externalRequest("REQUEST", 1, "20261022T120000Z", "")
	remove := failCalendarWrite(t, s, "calendar_scheduling_inbox", "INSERT", "")
	if ok, err := s.ImportCalendarMail(ctx, u.ID, raw); ok || err == nil {
		t.Fatal("inbox error ignored")
	}
	remove()
	if list, err := s.ListCalendarObjects(ctx, f.cal.ID); err != nil || len(list) != 0 {
		t.Fatal("partially saved event", err)
	}
	if ok, err := s.ImportCalendarMail(ctx, u.ID, raw); !ok || err != nil {
		t.Fatal(ok, err)
	}
	invites, err := s.ListCalendarInvitesForUser(ctx, u.ID, false)
	if err != nil || len(invites) != 1 {
		t.Fatal("unexpected invitations", err)
	}
	if _, err := s.RespondCalendarInvite(ctx, u.ID, invites[0].ID, "ACCEPTED", "", false, ""); err != nil {
		t.Fatal(err)
	}
	before, err := s.GetCalendarObjectByID(ctx, invites[0].CalendarObjectID)
	if err != nil {
		t.Fatal(err)
	}
	resent := strings.Replace(string(raw), "T120000Z\r\nSEQUENCE", "T150000Z\r\nSEQUENCE", 1)
	stale := strings.Replace(string(raw), "T120000Z\r\nSEQUENCE", "T130000Z\r\nSEQUENCE", 1)
	stale = strings.Replace(stale, "DTSTART:20261022T120000Z", "DTSTART:20261022T130000Z", 1)
	for _, mail := range []string{resent, stale} {
		if ok, err := s.ImportCalendarMail(ctx, u.ID, []byte(mail)); ok || err != nil {
			t.Fatal("changed on replay", ok, err)
		}
	}
	after, err := s.GetCalendarObjectByID(ctx, before.ID)
	if err != nil || after.ETag != before.ETag || !strings.Contains(after.Data, "PARTSTAT=ACCEPTED") {
		t.Fatal("lost prior response", err)
	}
	if inbox, err := s.ListCalendarSchedulingInbox(ctx, u.ID); err != nil || len(inbox) != 1 {
		t.Fatal("duplicate response", err)
	}
}

func TestExternalInviteIdentityAndOrder(t *testing.T) {
	f := newBookingFixture(t)
	ctx, s, u := t.Context(), f.s, f.user
	raw := externalRequest("REQUEST", 0, "20261022T120000Z", "")
	replace := func(before, after string) []byte { return []byte(strings.ReplaceAll(string(raw), before, after)) }
	for _, bad := range [][]byte{
		replace("owner@example.com", "another@example.com"),
		replace("guest@outside.example", "owner@example.com"),
		replace("Organizer <guest@outside.example>", "Another <other@outside.example>"),
		replace("method=REQUEST", "method=REPLY"),
		replace("SEQUENCE:0", "SEQUENCE:-3"),
		replace("DTSTART:20261022T120000Z", "DTSTART:bad"),
	} {
		if ok, err := s.ImportCalendarMail(ctx, u.ID, bad); ok || err != nil {
			t.Fatal("unrelated invitation", ok, err)
		}
	}
	if ok, err := s.ImportCalendarMail(ctx, u.ID, externalRequest("CANCEL", 1, "", "")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := s.ImportCalendarMail(ctx, u.ID, raw); ok || err != nil {
		t.Fatal(ok, err)
	}
	if current, err := s.ListCalendarInvitesForUser(ctx, u.ID, false); len(current) != 0 || err != nil {
		t.Fatal("tombstone exposed")
	}
	if ok, err := s.ImportCalendarMail(ctx, u.ID, externalRequest("REQUEST", 2, "20261022T140000Z", "")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := s.ImportCalendarMail(ctx, u.ID, replace("guest@outside.example", "another@outside.example")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if all, err := s.ListCalendarInvitesByEventUID(ctx, "external-1"); err != nil || len(all) != 2 || all[0].CalendarObjectID == all[1].CalendarObjectID {
		t.Fatal("organizer collision", err)
	}
}

func TestExternalInviteOccurrence(t *testing.T) {
	f := newBookingFixture(t)
	ctx, s, u := t.Context(), f.s, f.user
	series := externalRequest("REQUEST", 1, "20261022T120000Z", "RRULE:FREQ=DAILY;COUNT=4\r\n")
	rid := "20261023T120000Z"
	detached := "RECURRENCE-ID:" + rid + "\r\n"
	move := externalRequest("REQUEST", 2, "20261023T100000Z", detached)
	for _, raw := range [][]byte{series, move, externalRequest("CANCEL", 3, "", detached)} {
		if ok, err := s.ImportCalendarMail(ctx, u.ID, raw); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if ok, err := s.ImportCalendarMail(ctx, u.ID, raw); err != nil || ok {
			t.Fatal("replay", ok, err)
		}
	}
	o, e := s.GetCalendarObjectByUID(ctx, f.cal.ID, "external-1")
	if e != nil {
		t.Fatal(e)
	}
	occ, e := calutil.GetOccurrence(o.Data, "2026-10-23T12:00:00Z")
	if e != nil || occ.Status != "CANCELLED" || occ.Start.Hour() != 10 {
		t.Fatal("occurrence", e, o.Data)
	}
	if x, e := calutil.GetOccurrence(o.Data, "2026-10-24T12:00:00Z"); e != nil || x.Status == "CANCELLED" || x.Start.Hour() != 12 {
		t.Fatal("changed another day", e)
	}
}

func TestExternalInviteAlreadyAnswered(t *testing.T) {
	f := newBookingFixture(t)
	ctx, s, u := t.Context(), f.s, f.user
	raw := externalRequest("REQUEST", 1, "20261022T120000Z", "")
	if ok, err := s.ImportCalendarMail(ctx, u.ID, raw); !ok || err != nil {
		t.Fatal(ok, err)
	}
	items, err := s.ListCalendarInvitesForUser(ctx, u.ID, true)
	if err != nil || len(items) != 1 {
		t.Fatal(len(items), err)
	}
	inv := items[0]
	for _, answer := range []string{"ACCEPTED", "DECLINED", "TENTATIVE"} {
		obj, err := s.GetCalendarObjectByID(ctx, inv.CalendarObjectID)
		if err != nil {
			t.Fatal(err)
		}
		obj.Data, err = calutil.WithAttendeeStatus(obj.Data, inv.AttendeeEmail, answer)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.SaveCalendarObjectWithMail(ctx, obj, nil); err != nil {
			t.Fatal(err)
		}
		if _, err = s.db.ExecContext(ctx, s.rebind("UPDATE external_calendar_invites SET partstat='NEEDS-ACTION' WHERE id=?"), inv.ID); err != nil {
			t.Fatal(err)
		}
		obj, err = s.GetCalendarObjectByID(ctx, inv.CalendarObjectID)
		if err != nil {
			t.Fatal(err)
		}
		for _, pending := range []bool{false, true} {
			want := 1
			if pending && answer != "TENTATIVE" {
				want = 0
			}
			list, err := s.ListCalendarInvitesForUser(ctx, u.ID, pending)
			if err != nil || len(list) != want || want > 0 && list[0].PartStat != answer {
				t.Fatalf("answer=%s pending=%v count=%d err=%v", answer, pending, len(list), err)
			}
		}
		before, err := s.GetCalendarInvite(ctx, inv.ID)
		if err != nil || before.PartStat != "NEEDS-ACTION" {
			t.Fatal("listing modified the invite", err)
		}
		if _, err = s.ReplyCalendarInvite(ctx, u.ID, inv.ID, answer, nil, nil, "stale"); !errors.Is(err, ErrCalendarConflict) {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			updated, err := s.ReplyCalendarInvite(ctx, u.ID, inv.ID, answer, nil, nil, obj.ETag)
			if err != nil || updated.PartStat != answer {
				t.Fatal("repeated reply", err)
			}
		}
		after, err := s.GetCalendarInvite(ctx, inv.ID)
		if err != nil || after.PartStat != answer || calendarJobCount(t, s) != 0 {
			t.Fatal("status not repaired or duplicate mail queued", err)
		}
		saved, err := s.GetCalendarObjectByID(ctx, inv.CalendarObjectID)
		if err != nil || saved.ETag != obj.ETag {
			t.Fatal("event modified", err)
		}
	}
}

func TestExternalInviteIgnoresUnrelatedAnswers(t *testing.T) {
	_, data, _ := strings.Cut(string(externalRequest("REQUEST", 1, "20261022T120000Z", "")), "\r\n\r\n")
	data = strings.Replace(data, "NEEDS-ACTION", "ACCEPTED", 1)
	for name, body := range map[string]string{
		"organizer": strings.Replace(data, "guest@", "different@", 1),
		"uid":       strings.Replace(data, "external-1", "external-2", 1),
		"attendee":  strings.Replace(data, "owner@", "different@", 1),
		"cancelled": strings.Replace(data, "SUMMARY:", "STATUS:CANCELLED\r\nSUMMARY:", 1),
		"exception": strings.Replace(data, "SUMMARY:", "RECURRENCE-ID:20261022T120000Z\r\nSUMMARY:", 1),
		"invalid":   "bad ics",
	} {
		inv := CalendarInvite{EventUID: "external-1", AttendeeEmail: "owner@example.com", PartStat: "NEEDS-ACTION"}
		inv.readExternalResponse("guest@outside.example", body)
		if inv.PartStat != "NEEDS-ACTION" {
			t.Errorf("%s unexpectedly changed the response to %s", name, inv.PartStat)
		}
	}
}
