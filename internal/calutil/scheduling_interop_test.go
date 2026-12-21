// SPDX-License-Identifier: Apache-2.0
package calutil

import (
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"time"
)

func TestIncomingExchangeInvitation(t *testing.T) {
	raw, err := os.ReadFile("testdata/external-exchange.eml")
	if err != nil {
		t.Fatal(err)
	}
	m := IncomingInvitation(raw)
	if m == nil || m.Method != "REQUEST" || m.Sequence != 3 || len(m.Attendees) != 1 || m.Attendees[0].Email != "alice@example.com" {
		t.Fatalf("missing Exchange calendar fields: %+v", m)
	}
	if m.Start.UTC().Format(time.RFC3339) != "2026-12-24T07:00:00Z" || m.End.Sub(*m.Start) != time.Hour {
		t.Fatal(m.Start, m.End)
	}
	for _, data := range []string{m.Data, m.InboxData} {
		if !strings.Contains(data, "TZID:Europe/Moscow") || !strings.Contains(data, "DTSTART;TZID=Europe/Moscow:") ||
			strings.Contains(data, "VALARM") || strings.Contains(data, "ATTACH:") || strings.Contains(data, "Russian Standard Time") {
			t.Fatal(data)
		}
	}
	if strings.Contains(m.Data, "METHOD:") || !strings.Contains(m.InboxData, "METHOD:REQUEST") {
		t.Fatal(m.InboxData)
	}
}

func TestInvitationWithOrdinaryICSAlternative(t *testing.T) {
	raw, err := os.ReadFile("testdata/external-request.eml")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(string(raw), "METHOD:REQUEST\n")
	if len(parts) != 3 {
		t.Fatal("two alternatives expected")
	}
	for _, wire := range []string{
		parts[0] + "METHOD:REQUEST\n" + parts[1] + parts[2],
		strings.Replace(parts[0], "; method=REQUEST", "", 1) + parts[1] + "METHOD:REQUEST\n" + parts[2],
	} {
		if got := IncomingInvitation([]byte(wire)); got == nil || got.Method != "REQUEST" || !strings.Contains(got.InboxData, "METHOD:REQUEST") {
			t.Fatal("lost explicit invitation")
		}
	}
	for _, wire := range []string{
		parts[0] + "METHOD:REQUEST\n" + parts[1] + "METHOD:REPLY\n" + parts[2],
		parts[0] + "METHOD:REQUEST\n" + parts[1] + strings.Replace(parts[2], "UID:ya-local-check", "UID:other", 1),
	} {
		if got := IncomingInvitation([]byte(wire)); got != nil {
			t.Fatal("ambiguous mail imported")
		}
	}
}

func TestIncomingTimezoneRecurrenceAndException(t *testing.T) {
	const wire = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:dst-series\r\n" +
		"DTSTAMP:20260222T120000Z\r\nDTSTART;TZID=Eastern Standard Time:20260301T090000\r\nDTEND;TZID=Eastern Standard Time:20260301T100000\r\n" +
		"RRULE:FREQ=WEEKLY;COUNT=4\r\nEXDATE;TZID=Eastern Standard Time:20260315T090000\r\n" +
		"ORGANIZER:mailto:org@outside.example\r\nATTENDEE:mailto:alice@example.com\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	m := incomingPart(wire, "REQUEST", "org@outside.example")
	if m == nil || m.Start.UTC().Hour() != 14 {
		t.Fatal(m)
	}
	if _, err := GetOccurrence(m.Data, "2026-03-08T13:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := GetOccurrence(m.Data, "2026-03-15T13:00:00Z"); err == nil {
		t.Fatal("EXDATE ignored")
	}
	cancel := strings.Replace(wire, "METHOD:REQUEST", "METHOD:CANCEL", 1)
	cancel = strings.Replace(cancel, "RRULE:FREQ=WEEKLY;COUNT=4", "SEQUENCE:1\r\nRECURRENCE-ID;TZID=Eastern Standard Time:20260308T090000", 1)
	c := incomingPart(cancel, "CANCEL", "org@outside.example")
	if c == nil || c.RecurrenceID != "2026-03-08T13:00:00Z" {
		t.Fatal(c)
	}
}

func TestIncomingCalendarAttachmentsAndUUIDs(t *testing.T) {
	const wire = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:apple-test\r\nDTSTAMP:20261001T010000Z\r\n" +
		"SUMMARY:Встреча\r\nDTSTART;VALUE=DATE:20261027\r\nDTEND;VALUE=DATE:20261028\r\n" +
		"ORGANIZER;EMAIL=org@outside.example:urn:uuid:38210486-3ec9-4cc7-98a5-f98279d8749b\r\n" +
		"ATTENDEE;EMAIL=alice@example.com;RSVP=TRUE:urn:uuid:bebff8ae-ff10-470d-b0ef-30b1b8c2f418\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	mail := func(media, body string) []byte {
		return []byte("From: org@outside.example\r\nMIME-Version: 1.0\r\nContent-Type: " + media + "\r\nContent-Disposition: attachment; filename=\"Event.ICS\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte(body)) + "\r\n")
	}
	legacy := strings.Replace(wire, "Встреча", "\xc2\xf1\xf2\xf0\xe5\xf7\xe0", 1)
	if m := IncomingInvitation(mail("application/ics; charset=windows-1251", legacy)); m == nil || m.Summary != "Встреча" {
		t.Fatal("declared calendar charset was not decoded")
	}
	for _, media := range []string{"text/calendar", "text/ics", "application/ics", "application/icalendar", "application/x-ical", "text/x-vcalendar", "application/octet-stream", "text/plain"} {
		m := IncomingInvitation(mail(media, wire))
		if m == nil || !m.AllDay || m.Summary != "Встреча" || m.Organizer.Email != "org@outside.example" || len(m.Attendees) != 1 || m.Attendees[0].Email != "alice@example.com" {
			t.Errorf("%s: %+v", media, m)
		}
	}
	for _, body := range []string{
		strings.Replace(wire, "METHOD:REQUEST\r\n", "", 1),
		strings.Replace(wire, "METHOD:REQUEST", "METHOD:REPLY", 1),
		strings.Replace(wire, "METHOD:REQUEST", "METHOD:PUBLISH", 1),
		strings.Replace(wire, "EMAIL=org@outside.example", "EMAIL=other@outside.example", 1),
		strings.Replace(wire, "urn:uuid:38210486-3ec9-4cc7-98a5-f98279d8749b", "mailto:other@outside.example", 1),
		wire + wire,
	} {
		if m := IncomingInvitation(mail("application/ics", body)); m != nil {
			t.Fatalf("unexpected import: %s", body)
		}
	}
}
