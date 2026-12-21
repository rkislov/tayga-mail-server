// SPDX-License-Identifier: Apache-2.0
package dav

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/storage"
)

func receivedCalendar(method string, seq, hour int) string {
	s := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Remote//Calendar//EN\r\n"
	if method != "" {
		s += "METHOD:" + method + "\r\n"
	}
	s += fmt.Sprintf("BEGIN:VEVENT\r\nUID:external-dav\r\nDTSTAMP:20261023T010000Z\r\nSEQUENCE:%d\r\n", seq)
	s += "ORGANIZER;EMAIL=remote@outside.example:urn:uuid:38210486-3ec9-4cc7-98a5-f98279d8749b\r\n"
	if method != "CANCEL" {
		s += "ATTENDEE;EMAIL=participant@example.com;RSVP=TRUE;PARTSTAT=NEEDS-ACTION:urn:uuid:bebff8ae-ff10-470d-b0ef-30b1b8c2f418\r\n"
		s += fmt.Sprintf("DTSTART;TZID=Russian Standard Time:20261110T%02d0000\r\nDURATION:PT1H\r\nSUMMARY:External\r\n", hour)
	}
	return s + "END:VEVENT\r\nEND:VCALENDAR\r\n"
}

func (f *schedulingFixture) receiveExternal(method string, seq, hour int, want bool) {
	f.t.Helper()
	data := receivedCalendar(method, seq, hour)
	mail := "From: remote@outside.example\r\nTo: participant@example.com\r\nMIME-Version: 1.0\r\nContent-Type: text/calendar; method=" + method + "\r\n\r\n" + data
	got, err := f.store.ImportCalendarMail(f.ctx, f.users[1].ID, []byte(mail))
	if err != nil || got != want {
		f.t.Fatalf("import %s %d: changed=%t want=%t err=%v", method, seq, got, want, err)
	}
}

func TestExternalExchangeCalDAVResponse(t *testing.T) {
	f := newSchedulingFixture(t)
	raw, err := os.ReadFile("../calutil/testdata/external-exchange.eml")
	if err != nil {
		t.Fatal(err)
	}
	mail := strings.ReplaceAll(string(raw), "alice@example.com", f.users[1].Email)
	if ok, err := f.store.ImportCalendarMail(f.ctx, f.users[1].ID, []byte(mail)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	path := f.participantPath(1)
	before := f.call(1, "GET", path, "", 200)
	reply, err := calutil.WithAttendeeStatus(before.Body.String(), f.users[1].Email, "ACCEPTED")
	if err != nil {
		t.Fatal(err)
	}
	f.call(1, "PUT", path, reply, 201, "If-Schedule-Tag-Match", before.Header().Get("Schedule-Tag"))
	job, err := f.store.ClaimCalendarDelivery(f.ctx)
	if err != nil || job.Recipient != "organizer@outside.example" || !strings.Contains(string(job.Data), "method=REPLY") {
		t.Fatal("Exchange MAILTO response was not queued", err)
	}
}

func TestExternalCalDAVInvitationAndReply(t *testing.T) {
	f := newSchedulingFixture(t)
	f.receiveExternal("REQUEST", 1, 15, true)
	f.receiveExternal("REQUEST", 1, 15, false)
	inbox := f.inbox(1)
	if len(inbox) != 1 || len(f.inbox(0)) != 0 || len(f.inbox(2)) != 0 {
		t.Fatal("wrong inbox recipients")
	}
	inboxPath := calInbox(f.users[1].Email) + inbox[0].ID + ".ics"
	f.call(2, "GET", inboxPath, "", 403)
	item := f.call(1, "GET", inboxPath, "", 200)
	if !strings.Contains(item.Body.String(), "METHOD:REQUEST") {
		t.Fatal(item.Body.String())
	}
	f.call(1, "DELETE", inboxPath, "", 204, "If-Match", inbox[0].ETag)
	f.receiveExternal("REQUEST", 1, 15, false)
	if len(f.inbox(1)) != 0 {
		t.Fatal("dismissed scheduling message returned")
	}
	path := f.participantPath(1)
	before := f.call(1, "GET", path, "", 200)
	if strings.Contains(before.Body.String(), "METHOD:") || !strings.Contains(before.Body.String(), "DTSTART;TZID=Europe/Moscow:") {
		t.Fatal(before.Body.String())
	}
	reply, err := calutil.WithAttendeeStatus(before.Body.String(), f.users[1].Email, "ACCEPTED")
	if err != nil {
		t.Fatal(err)
	}
	f.call(1, "PUT", path, reply, 201, "If-Schedule-Tag-Match", before.Header().Get("Schedule-Tag"))
	job, err := f.store.ClaimCalendarDelivery(f.ctx)
	if err != nil || job.Recipient != "remote@outside.example" || job.Sender != f.users[1].Email || !strings.Contains(string(job.Data), "method=REPLY") {
		t.Fatal(job, err)
	}
	f.receiveExternal("REQUEST", 2, 17, true)
	f.receiveExternal("REQUEST", 1, 15, false)
	if f.participantPath(1) != path {
		t.Fatal("reschedule changed object path")
	}
	after := f.call(1, "GET", path, "", 200)
	if !strings.Contains(after.Body.String(), "T170000") || !strings.Contains(after.Body.String(), "NEEDS-ACTION") {
		t.Fatal(after.Body.String())
	}
	f.call(1, "PUT", path, reply, 412, "If-Schedule-Tag-Match", before.Header().Get("Schedule-Tag"))
	f.receiveExternal("CANCEL", 3, 0, true)
	f.receiveExternal("CANCEL", 3, 0, false)
	f.receiveExternal("REQUEST", 2, 17, false)
	updates := f.inbox(1)
	if len(updates) != 2 || !strings.Contains(updates[1].Data, "METHOD:CANCEL") {
		t.Fatal(updates)
	}
	if !strings.Contains(f.call(1, "GET", path, "", 200).Body.String(), "STATUS:CANCELLED") {
		t.Fatal("cancel not visible")
	}
	f.call(1, "DELETE", path, "", 204)
	f.receiveExternal("REQUEST", 2, 17, false)
	if rows, err := f.store.ListCalendarInvitesForUser(f.ctx, f.users[1].ID, false); err != nil || len(rows) != 0 {
		t.Fatal("cancelled event was restored", err)
	}
}

func TestExternalCalDAVSavedBeforeMail(t *testing.T) {
	f := newSchedulingFixture(t)
	path := calObjectPath(f.users[1].Email, "default", "client-import.ics")
	data := receivedCalendar("", 1, 11)
	created := f.call(1, "PUT", path, data, 201, "If-None-Match", "*")
	if created.Header().Get("ETag") != "" {
		t.Fatal("normalized PUT must require a fresh GET")
	}
	if f.participantPath(1) != path || len(f.inbox(1)) != 0 {
		t.Fatal("created a second copy")
	}
	f.receiveExternal("REQUEST", 1, 11, false)
	if _, err := f.store.ClaimCalendarDelivery(f.ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("unrequested mail: %v", err)
	}
	current := f.call(1, "GET", path, "", 200)
	reply, err := calutil.WithAttendeeStatus(current.Body.String(), f.users[1].Email, "TENTATIVE")
	if err != nil {
		t.Fatal(err)
	}
	f.call(1, "PUT", path, reply, 201, "If-Match", current.Header().Get("ETag"))
	invites, err := f.store.ListCalendarInvitesForUser(f.ctx, f.users[1].ID, false)
	if err != nil || len(invites) != 1 || invites[0].PartStat != "TENTATIVE" {
		t.Fatal(invites, err)
	}
	f.receiveExternal("REQUEST", 2, 16, true)
	if f.participantPath(1) != path {
		t.Fatal("mail did not update original copy")
	}
	f.call(2, "PUT", calObjectPath(f.users[2].Email, "default", "other.ics"), data, 201, "If-None-Match", "*")
	if other, err := f.store.ListCalendarInvitesForUser(f.ctx, f.users[2].ID, false); err != nil || len(other) != 0 {
		t.Fatal("unrelated calendar registered as attendee", err)
	}
}
