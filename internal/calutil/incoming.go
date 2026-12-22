// SPDX-License-Identifier: Apache-2.0
package calutil

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-message"
	"github.com/emersion/go-message/charset"
	msgmail "github.com/emersion/go-message/mail"
)

const MaxInvitationMail = 32 << 20

// IncomingMeeting contains one scheduling identity, not all the MIME
// alternatives. An empty result means ordinary mail, including replies.
type IncomingMeeting struct {
	ParseResult
	Data         string
	InboxData    string // sanitized scheduling message with METHOD, never the personal copy
	Stamp        int64
	RecurrenceID string
	// HistorySource is a filter for the optional historical scan, never proof of origin.
	HistorySource string
}

// ReadSchedulingPart bounds the decoded text. go-message already converts
// text/* but not application/ics attachments declaring a legacy charset.
func ReadSchedulingPart(body io.Reader, media, cs string) (string, error) {
	if cs != "" && !strings.HasPrefix(media, "text/") {
		reader, err := charset.Reader(cs, body)
		if err != nil {
			return "", err
		}
		body = reader
	}
	data, err := io.ReadAll(io.LimitReader(body, (1<<20)+1))
	if err != nil {
		return "", err
	}
	if len(data) > 1<<20 || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", errors.New("invalid or oversized calendar part")
	}
	return string(data), nil
}

func IncomingInvitation(raw []byte) *IncomingMeeting {
	if len(raw) == 0 || len(raw) > MaxInvitationMail {
		return nil
	}
	r, err := msgmail.CreateReader(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) || r == nil {
		return nil
	}
	defer r.Close()
	if strings.EqualFold(r.Header.Get("X-Virus-Status"), "Quarantined") || strings.EqualFold(r.Header.Get("X-Spam-Flag"), "YES") {
		return nil
	}
	// A delivery report can enclose an exact copy of the original request.
	if typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); typ == "multipart/report" {
		return nil
	}
	from, err := r.Header.AddressList("From")
	if err != nil || len(from) != 1 || len(r.Header.Values("From")) != 1 {
		return nil
	}
	var result *IncomingMeeting
	for i := 0; i < 128; i++ {
		part, err := r.NextPart()
		if err == io.EOF {
			// A plain calendar export can accompany an explicit iTIP part.
			// It must never by itself initiate scheduling.
			if result != nil && result.Method == "" {
				return nil
			}
			return result
		}
		if err != nil && !message.IsUnknownCharset(err) || part == nil {
			return nil
		}
		typ, params, e := mime.ParseMediaType(part.Header.Get("Content-Type"))
		if e != nil && part.Header.Get("Content-Type") != "" {
			continue
		}
		_, disposition, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		var invite *IncomingMeeting
		if IsTNEFPart(typ, params["name"]) || IsTNEFPart(typ, disposition["filename"]) {
			invite = tnefInvitation(part.Body, &r.Header, from[0].Address)
			if invite != nil {
				invite.HistorySource = "exchange"
			}
		} else {
			if !IsSchedulingPart(typ, params["name"]) && !IsSchedulingPart(typ, disposition["filename"]) {
				continue
			}
			data, e := ReadSchedulingPart(part.Body, typ, params["charset"])
			if e != nil {
				return nil
			}
			invite = incomingPart(data, strings.ToUpper(strings.TrimSpace(params["method"])), from[0].Address)
		}
		// Never reinterpret a REPLY with an attached copy of the original
		// REQUEST. A provider can send both inline and attachment alternatives.
		if invite == nil {
			return nil
		}
		if result != nil {
			conflictingMethods := result.Method != "" && invite.Method != "" && result.Method != invite.Method
			if conflictingMethods || result.UID != invite.UID || result.Sequence != invite.Sequence ||
				result.RecurrenceID != invite.RecurrenceID || !sameTime(result.Start, invite.Start) || !sameTime(result.End, invite.End) {
				return nil
			}
			if result.Method == "" {
				result = invite
			}
			continue
		}
		result = invite
	}
	return nil
}

func incomingPart(data, method, from string) *IncomingMeeting {
	cal, err := decodeSchedulingICS(data)
	if err != nil {
		return nil
	}
	p := parseDecodedICS(cal, "")
	if !strings.EqualFold(p.Organizer.Email, from) {
		return nil
	}
	return incomingCalendar(cal, p, method)
}

// CalDAVInvitation recognizes an attendee's own copy, explicitly saved by
// their authenticated client. It is not a way to deliver mail to other users.
func CalDAVInvitation(data string) *IncomingMeeting {
	if len(data) > 1<<20 {
		return nil
	}
	cal, err := decodeSchedulingICS(data)
	if err != nil || cal.Props.Get("METHOD") != nil {
		return nil
	}
	p := parseDecodedICS(cal, "")
	if p.Organizer.Email == "" || len(p.Attendees) == 0 ||
		p.Organizer.ScheduleAgent != "" && !strings.EqualFold(p.Organizer.ScheduleAgent, "SERVER") {
		return nil
	}
	m := incomingCalendar(cal, p, "")
	if m == nil || m.RecurrenceID != "" {
		return nil
	}
	return m
}

func incomingCalendar(cal *ical.Calendar, p ParseResult, method string) *IncomingMeeting {
	if p.UID == "" || len(p.UID) > 512 || strings.ContainsAny(p.UID, "\r\n") || len(p.Attendees) > 512 ||
		len(cal.Props.Values("METHOD")) > 1 {
		return nil
	}
	if p.Method == "" && cal.Props.Get("METHOD") == nil {
		p.Method = method
	}
	if method != "" && p.Method != method || p.Method != "" && p.Method != "REQUEST" && p.Method != "CANCEL" {
		return nil
	}
	if p.Method != "CANCEL" && (p.Start == nil || p.Start.IsZero() || p.End == nil || !p.End.After(*p.Start) || strings.EqualFold(p.Status, "CANCELLED")) {
		return nil
	}
	addr, err := mail.ParseAddress(p.Organizer.Email)
	if err != nil || addr.Address != p.Organizer.Email {
		return nil
	}
	_, master, err := validateRecurrenceCalendar(cal)
	if err != nil {
		return nil
	}
	out := &IncomingMeeting{ParseResult: p}
	product, _ := cal.Props.Text("PRODID")
	product = strings.ToLower(product)
	switch {
	case strings.Contains(product, "yandex"):
		out.HistorySource = "yandex"
	case strings.Contains(product, "microsoft") && (strings.Contains(product, "exchange") || strings.Contains(product, "outlook")):
		out.HistorySource = "exchange"
	}
	for _, c := range cal.Children {
		if c.Name == "VTIMEZONE" {
			continue
		}
		if c.Name != "VEVENT" || len(c.Props.Values("UID")) != 1 || len(c.Props.Values("ORGANIZER")) != 1 ||
			len(c.Props.Values("SEQUENCE")) > 1 || len(c.Props.Values("DTSTAMP")) > 1 ||
			len(c.Props.Values("RECURRENCE-ID")) > 1 || len(c.Props.Values("DTSTART")) > 1 || len(c.Props.Values("DTEND")) > 1 {
			return nil
		}
		org := c.Props.Get("ORGANIZER")
		if !strings.EqualFold(org.Value, "mailto:"+addr.Address) {
			return nil
		}
		if seq := c.Props.Get("SEQUENCE"); seq != nil {
			n, e := seq.Int()
			if e != nil || n < 0 || n > 2147483647 {
				return nil
			}
		}
		// An inbound invitation cannot inject alarms or local delivery controls.
		c.Children = nil
		for _, kind := range []string{"ORGANIZER", "ATTENDEE"} {
			for _, prop := range c.Props.Values(kind) {
				for _, key := range []string{"SCHEDULE-AGENT", "SCHEDULE-STATUS", "SCHEDULE-FORCE-SEND"} {
					delete(prop.Params, key)
				}
			}
		}
		delete(c.Props, "ATTACH")
	}
	if stamp := master.Props.Get("DTSTAMP"); stamp != nil {
		t, e := stamp.DateTime(time.UTC)
		if e != nil {
			return nil
		}
		out.Stamp = t.Unix()
	}
	out.RecurrenceID, err = meetingComponentKey(master)
	if err != nil || out.RecurrenceID != "" && len(cal.Events()) != 1 {
		return nil
	}
	if p.Method == "" {
		// Only metadata is needed for a CalDAV object or a MIME alternative.
		return out
	}
	cal.Props.SetText("METHOD", p.Method)
	out.InboxData, err = encode(cal)
	if err != nil {
		return nil
	}
	delete(cal.Props, "METHOD")
	out.Data, err = encode(cal)
	if err != nil {
		return nil
	}
	out.source = out.Data
	return out
}

// SameRequest ignores timestamps, personal alarms and attendee responses.
// Some servers regenerate DTSTAMP when retrying the same scheduling mail.
func (m *IncomingMeeting) SameRequest(previous string) bool {
	if m.Method != "REQUEST" || m.RecurrenceID != "" || previous == "" {
		return false
	}
	before, err := ical.NewDecoder(strings.NewReader(previous)).Decode()
	if err != nil {
		return false
	}
	after, err := ical.NewDecoder(strings.NewReader(m.Data)).Decode()
	return err == nil && schedulingFingerprint(before.Component) == schedulingFingerprint(after.Component)
}

// Compare the organizer's revision, never the transport delivery date.
// Cancellation wins a tie. A replay cannot undo a participant's answer.
func (m *IncomingMeeting) Newer(sequence int, stamp int64, cancelled bool) bool {
	if m.Sequence != sequence {
		return m.Sequence > sequence
	}
	if cancelled {
		return false
	}
	if m.Stamp != stamp {
		return m.Stamp > stamp
	}
	return m.Method == "CANCEL"
}

// Apply incoming changes to the attendee's copy only. A CANCEL can lack
// dates and summary. For a detached change, keep the rest of the series.
func (m *IncomingMeeting) Apply(previous, attendee, status string) (string, error) {
	before := previous
	if m.RecurrenceID != "" {
		if previous == "" {
			return "", nil
		}
		occ, err := GetOccurrence(previous, m.RecurrenceID)
		if err != nil {
			return "", nil
		}
		before = occ.source
		cal, _, err := DecodeICS(before)
		if err != nil {
			return "", err
		}
		var stamp int64
		if ts := MasterEvent(cal).Props.Get("DTSTAMP"); ts != nil {
			if t, e := ts.DateTime(time.UTC); e == nil {
				stamp = t.Unix()
			}
		}
		if !m.Newer(occ.Sequence, stamp, strings.EqualFold(occ.Status, "CANCELLED")) {
			return "", nil
		}
	}
	var data string
	var err error
	if m.Method == "CANCEL" {
		if before == "" {
			return "", nil
		}
		cal, _, e := DecodeICS(before)
		if e != nil {
			return "", e
		}
		for _, ev := range cal.Events() {
			ev.Props.SetText("STATUS", "CANCELLED")
			ev.Props.SetDateTime("DTSTAMP", time.Unix(m.Stamp, 0).UTC())
			seq := ical.NewProp("SEQUENCE")
			seq.Value = strconv.Itoa(m.Sequence)
			ev.Props.Set(seq)
		}
		data, err = encode(cal)
	} else {
		data, err = MergeMeetingCopy(m.Data, before)
		if err == nil {
			cal, _, e := DecodeICS(data)
			if e != nil {
				return "", e
			}
			found := false
			for _, a := range MasterEvent(cal).Props.Values("ATTENDEE") {
				if strings.EqualFold(attendeeFromProp(a).Email, attendee) {
					a.Params.Set("PARTSTAT", status)
					if status == "NEEDS-ACTION" {
						a.Params.Set("RSVP", "TRUE")
					} else {
						a.Params.Set("RSVP", "FALSE")
					}
					found = true
				}
			}
			if !found {
				return "", nil
			}
			data, err = encode(cal)
		}
	}
	if err != nil {
		return "", err
	}
	if m.RecurrenceID != "" {
		return MergeOccurrence(previous, data)
	}
	return data, nil
}

// ExternalReply emits only the participant's answer and scheduling identity.
// Never reflect remote extensions, URLs, other attendees or private alarms.
func ExternalReply(p ParseResult, responder Attendee, comment string) (string, error) {
	reply := Event{UID: p.UID, Summary: p.Summary, Start: p.Start, End: p.End, AllDay: p.AllDay, Sequence: p.Sequence,
		Organizer: Attendee{Email: p.Organizer.Email}, Attendees: []Attendee{responder}, Comment: comment}
	cal, err := buildCalendar("REPLY", reply)
	if err != nil {
		return "", err
	}
	original, _, err := DecodeICS(p.source)
	if err != nil {
		return "", err
	}
	if id := MasterEvent(original).Props.Get("RECURRENCE-ID"); id != nil {
		t, err := id.DateTime(time.UTC)
		if err != nil {
			return "", err
		}
		if dateProp(id) {
			MasterEvent(cal).Props.SetDate("RECURRENCE-ID", t)
		} else {
			MasterEvent(cal).Props.SetDateTime("RECURRENCE-ID", t.UTC())
		}
	}
	return encode(cal)
}
