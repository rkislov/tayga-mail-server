// SPDX-License-Identifier: Apache-2.0
package calutil

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	msgmail "github.com/emersion/go-message/mail"
)

func tnefMethod(class string) string {
	switch strings.ToLower(class) {
	case "ipm.microsoft schedule.mtgreq", "ipm.schedule.meeting.request":
		return "REQUEST"
	case "ipm.microsoft schedule.mtgcncl", "ipm.schedule.meeting.canceled", "ipm.schedule.meeting.cancelled":
		return "CANCEL"
	case "", "ipm.note", "ipm.microsoft mail.note":
		return ""
	default:
		return "unsupported"
	}
}

func (p tnefProperties) date(keys ...int) *time.Time {
	for _, id := range keys {
		if v := p[id]; v.typ == 0x40 {
			ticks := binary.LittleEndian.Uint64(v.raw)
			if ticks == 0 {
				continue
			}
			t := time.Unix(int64(ticks/10000000)-11644473600, 0).UTC()
			if t.Year() > 9999 {
				return nil
			}
			return &t
		}
	}
	return nil
}

// MS-OXCICAL 2.1.3.1.1.20.26. The instance date is not part of a series UID.
func tnefUID(goid []byte) (string, bool) {
	if len(goid) < 40 || len(goid) > 568 || !bytes.Equal(goid[:16], []byte("\x04\x00\x00\x00\x82\x00\xe0\x00\x74\xc5\xb7\x10\x1a\x82\xe0\x08")) ||
		int(binary.LittleEndian.Uint32(goid[36:])) != len(goid)-40 {
		return "", false
	}
	detached := binary.LittleEndian.Uint32(goid[16:]) != 0
	const marker = "vCal-Uid\x01\x00\x00\x00"
	if bytes.HasPrefix(goid[40:], []byte(marker)) {
		uid := strings.TrimSuffix(string(goid[40+len(marker):]), "\x00")
		if !utf8.ValidString(uid) || strings.ContainsAny(uid, "\x00\r\n") {
			return "", false
		}
		return uid, detached
	}
	clean := bytes.Clone(goid)
	clear(clean[16:20])
	return strings.ToUpper(hex.EncodeToString(clean)), detached
}

func (m *tnefMessage) zone() *time.Location {
	for _, id := range []int{0x8260, 0x825e} {
		blob := m.props.binary(appointmentSet + id)
		if len(blob) < 8 {
			continue
		}
		n := 2 * int(binary.LittleEndian.Uint16(blob[6:]))
		if n == 0 || n > 512 || 8+n > len(blob) {
			continue
		}
		key := tnefText(tnefValue{0x1f, blob[8 : 8+n]}, 0)
		if id := IANAZoneID(key); id != "" && id != "Local" {
			if loc, err := time.LoadLocation(id); err == nil {
				return loc
			}
		}
	}
	if key := tnefText(m.props[appointmentSet+0x8234], m.codepage); key != "" && key != "Local" {
		if loc, err := time.LoadLocation(IANAZoneID(key)); err == nil {
			return loc
		}
	}
	return time.UTC
}

func tnefInvitation(body io.Reader, h *msgmail.Header, from string) *IncomingMeeting {
	data, err := io.ReadAll(io.LimitReader(body, maxTNEF+1))
	if err != nil {
		return nil
	}
	m := decodeTNEF(data)
	if m == nil {
		return nil
	}
	p := m.props
	method := tnefMethod(m.class)
	if other := tnefMethod(tnefText(p[0x001a], m.codepage)); other != "" {
		if method != "" && method != other {
			return nil
		}
		method = other
	}
	if method == "unsupported" {
		return nil
	}
	goid := p.binary(meetingSet + 3)
	if goid == nil {
		goid = p.binary(meetingSet + 0x23)
	}
	uid, detached := tnefUID(goid)
	if m.ics != nil {
		invite := incomingPart(string(m.ics), method, from)
		if invite == nil || invite.Method == "" || goid != nil && invite.UID != uid {
			return nil
		}
		return invite
	}
	if method == "" || uid == "" {
		return nil
	}
	// When TNEF is carried in MIME the To/Cc headers supply the recipients
	// (MS-OXTNEF 2.2.3). Never infer an attendee from the delivery mailbox.
	for _, id := range []int{0x5d02, 0x0065, 0x5d01, 0x0c1f} {
		smtp := tnefText(p[id], m.codepage)
		if strings.Contains(smtp, "@") {
			if !strings.EqualFold(smtp, from) {
				return nil
			}
			break
		}
	}
	ev := Event{UID: uid, Organizer: Attendee{Email: from}, Sequence: p.number(appointmentSet + 0x8201),
		Summary: tnefText(p[0x0037], m.codepage), Location: tnefText(p[appointmentSet+0x8208], m.codepage),
		Description: tnefText(p[0x1000], m.codepage), AllDay: p.number(appointmentSet+0x8215) != 0,
		Start: p.date(appointmentSet+0x820d, commonSet+0x8516, 0x0060), End: p.date(appointmentSet+0x820e, commonSet+0x8517, 0x0061)}
	if ev.Summary == "" {
		ev.Summary = m.subject
	}
	if ev.Summary == "" {
		ev.Summary, _ = h.Subject()
	}
	seen := map[string]bool{}
	for _, name := range []string{"To", "Cc"} {
		for _, s := range h.Values(name) {
			recipients, err := msgmail.ParseAddressList(s)
			if err != nil {
				return nil
			}
			for _, a := range recipients {
				key := strings.ToLower(a.Address)
				if seen[key] || strings.EqualFold(key, from) {
					continue
				}
				if len(seen) >= 512 || strings.ContainsAny(key, "\r\n") {
					return nil
				}
				seen[key] = true
				guest := Attendee{Email: a.Address, RSVP: true}
				if name == "Cc" {
					guest.Role = "OPT-PARTICIPANT"
				}
				ev.Attendees = append(ev.Attendees, guest)
			}
		}
	}
	if method == "REQUEST" && len(ev.Attendees) == 0 {
		return nil
	}
	if method == "CANCEL" {
		ev.Status = "CANCELLED"
	}
	cal, err := buildCalendar(method, ev)
	if err != nil {
		return nil
	}
	props := MasterEvent(cal).Props
	// Do not generate a fresh DTSTAMP each time the same mail is scanned.
	if stamp := p.date(appointmentSet+0x8202, 0x0039, 0x3008); stamp != nil {
		props.SetDateTime("DTSTAMP", *stamp)
	} else if stamp, err := h.Date(); err == nil {
		props.SetDateTime("DTSTAMP", stamp.UTC())
	} else {
		delete(props, "DTSTAMP")
	}
	loc := m.zone()
	recurring := p.number(appointmentSet+0x8223) != 0 || p.binary(appointmentSet+0x8216) != nil
	original := p.date(appointmentSet + 0x8228)
	if (detached || p.number(meetingSet+0x000a) != 0) && original == nil {
		return nil
	} // never cancel a whole series for one occurrence
	for name, t := range map[string]*time.Time{"DTSTART": ev.Start, "DTEND": ev.End, "RECURRENCE-ID": original} {
		if t == nil {
			continue
		}
		if ev.AllDay {
			local := t.In(loc)
			if local.Hour() != 0 || local.Minute() != 0 || local.Second() != 0 {
				return nil
			}
			props.SetDate(name, local)
		} else {
			props.SetDateTime(name, t.In(loc))
		}
	}
	if recurring && original == nil && method == "REQUEST" {
		if ev.Start == nil || !tnefRecurrence(cal, p.binary(appointmentSet+0x8216), ev.Start.In(loc), ev.AllDay, m.codepage) {
			return nil
		}
	}
	wire, err := encode(cal)
	if err != nil || len(wire) > 1<<20 {
		return nil
	}
	return incomingPart(wire, method, from)
}
