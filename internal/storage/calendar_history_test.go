// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/calutil"
)

func historyRequest(method string, sequence int, start, extra string) []byte {
	return []byte(strings.ReplaceAll(string(externalRequest(method, sequence, start, extra)), "-//Test//EN", "-//Yandex//Calendar//EN"))
}

func TestCalendarHistorySavedCopy(t *testing.T) {
	f := newBookingFixture(t)
	ctx, s, u := t.Context(), f.s, f.user
	req := historyRequest("REQUEST", 1, "20261022T120000Z", "RRULE:FREQ=DAILY;COUNT=4\r\n")
	m := calutil.IncomingInvitation(req)
	data, err := m.Apply("", u.Email, "ACCEPTED")
	if err != nil {
		t.Fatal(err)
	}
	o, err := s.UpsertCalendarObject(ctx, &CalendarObject{CalendarID: f.cal.ID, UID: m.UID, HrefName: "saved.ics", Data: data, Component: "VEVENT", DTStart: m.Start, DTEnd: m.End})
	if err != nil {
		t.Fatal(err)
	}
	apply := func(msg []byte, want bool) {
		t.Helper()
		ok, e := s.ImportCalendarHistory(ctx, u.ID, msg, nil)
		if e != nil || ok != want {
			t.Fatalf("import %t, want %t error %v", ok, want, e)
		}
	}
	apply(req, true)
	apply(req, false)
	invites, e := s.ListCalendarInvitesForUser(ctx, u.ID, false)
	if e != nil || len(invites) != 1 || invites[0].PartStat != "ACCEPTED" || invites[0].CalendarObjectID != o.ID {
		t.Fatal("previous RSVP lost", e)
	}
	current, e := s.GetCalendarObjectByID(ctx, o.ID)
	if e != nil || current.ETag != o.ETag {
		t.Fatal("saved object rewritten", e)
	}
	rid := "RECURRENCE-ID:20261023T120000Z\r\n"
	move := historyRequest("REQUEST", 2, "20261023T100000Z", rid)
	apply(move, true)
	apply(historyRequest("CANCEL", 3, "", rid), true)
	apply(move, false)
	apply(req, false)
	current, e = s.GetCalendarObjectByID(ctx, o.ID)
	if e != nil {
		t.Fatal(e)
	}
	day, e := calutil.GetOccurrence(current.Data, "2026-10-23T12:00:00Z")
	if e != nil || day.Status != "CANCELLED" || day.Start.Hour() != 10 {
		t.Fatal("bad exception", e)
	}
	next, e := calutil.GetOccurrence(current.Data, "2026-10-24T12:00:00Z")
	if e != nil || next.Status == "CANCELLED" || next.Start.Hour() != 12 {
		t.Fatal("neighbour changed", e)
	}
	if calendarJobCount(t, s) != 0 {
		t.Fatal("unexpected RSVP")
	}
}

func TestCalendarHistoryProtectsLocalAndNewer(t *testing.T) {
	f := newBookingFixture(t)
	ctx, s, u := t.Context(), f.s, f.user
	start := time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	data, e := calutil.BuildSimpleVEVENT(calutil.Event{UID: "external-1", Summary: "Personal", Start: &start, End: &end})
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.UpsertCalendarObject(ctx, &CalendarObject{CalendarID: f.cal.ID, UID: "external-1", HrefName: "personal.ics", Data: data, Component: "VEVENT", DTStart: &start, DTEnd: &end})
	if e != nil {
		t.Fatal(e)
	}
	msg := historyRequest("REQUEST", 1, "20261022T120000Z", "")
	if ok, e := s.ImportCalendarHistory(ctx, u.ID, msg, nil); e != nil || ok {
		t.Fatal("local UID reused", e)
	}
	other := func(b []byte) []byte { return []byte(strings.ReplaceAll(string(b), "external-1", "external-2")) }
	if ok, e := s.ImportCalendarMail(ctx, u.ID, other(historyRequest("CANCEL", 4, "", ""))); e != nil || !ok {
		t.Fatal(e)
	}
	if ok, e := s.ImportCalendarHistory(ctx, u.ID, other(msg), nil); e != nil || ok {
		t.Fatal("late resurrection", e)
	}
	if ok, e := s.ImportCalendarHistory(ctx, u.ID, other(historyRequest("REQUEST", 8, "20261022T120000Z", "")), nil); e != nil || !ok {
		t.Fatal(e)
	}
	if ok, e := s.ImportCalendarHistory(ctx, u.ID, other(historyRequest("CANCEL", 6, "", "")), nil); e != nil || ok {
		t.Fatal("stale cancellation", e)
	}
	objects, e := s.ListCalendarObjects(ctx, f.cal.ID)
	if e != nil || len(objects) != 2 {
		t.Fatal(len(objects), e)
	}
}
