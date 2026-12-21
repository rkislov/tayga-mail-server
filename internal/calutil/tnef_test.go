// SPDX-License-Identifier: Apache-2.0
package calutil

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"os"
	"strings"
	"testing"
	"time"
)

func tnefAttr(level byte, tag uint32, data []byte) []byte {
	b := binary.LittleEndian.AppendUint32([]byte{level}, tag)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(data)))
	var sum uint16
	for _, c := range data {
		sum += uint16(c)
	}
	return binary.LittleEndian.AppendUint16(append(b, data...), sum)
}
func tnefMail(media string, data []byte) []byte {
	return []byte("From: organizer@outside.example\r\nTo: alice@example.com\r\nContent-Type: " + media + "\r\nContent-Disposition: attachment; filename=winmail.dat\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(data))
}

func TestTNEFMeeting(t *testing.T) {
	b, err := os.ReadFile("testdata/external-tnef.eml")
	if err != nil {
		t.Fatal(err)
	}
	m := IncomingInvitation(b)
	if m == nil || m.UID != "outlook-42@outside.example" || m.Summary != "Обсуждение проекта" || m.Location != "Зал №2" || m.Sequence != 2 || m.Method != "REQUEST" || len(m.Attendees) != 1 || m.Attendees[0].Email != "alice@example.com" || m.Start.Hour() != 7 || m.End.Hour() != 8 {
		t.Fatalf("missing MAPI fields: %+v", m)
	}
	encodedTo := bytes.Replace(b, []byte("To: Alice"), []byte("To: =?windows-1251?Q?=C0=EB=E8=F1=E0?="), 1)
	if IncomingInvitation(encodedTo) == nil {
		t.Fatal("legacy Outlook name lost")
	}
	if IncomingInvitation(bytes.Replace(b, []byte("organizer@"), []byte("other@"), 1)) != nil {
		t.Fatal("mismatched sender")
	}
	_, body, _ := strings.Cut(string(b), "\n\n")
	blob, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		t.Fatal(err)
	}
	if again := IncomingInvitation(tnefMail("application/octet-stream", blob)); again == nil || again.Stamp != m.Stamp || again.Newer(m.Sequence, m.Stamp, false) {
		t.Fatal("repeat changed ordering")
	}
	pos := bytes.Index(blob, []byte("IPM.Microsoft"))
	props := blob[pos+len("IPM.Microsoft Schedule.MtgReq")+3:]
	withClass := func(c string) *IncomingMeeting {
		wire := append(bytes.Clone(blob[:pos-9]), tnefAttr(1, 0x78008, []byte(c+"\x00"))...)
		return IncomingInvitation(tnefMail("application/vnd.ms-tnef", append(wire, props...)))
	}
	if cancel := withClass("IPM.Microsoft Schedule.MtgCncl"); cancel == nil || cancel.Method != "CANCEL" || cancel.UID != m.UID || !cancel.Newer(m.Sequence, m.Stamp, false) {
		t.Fatal("cancellation lost")
	}
	if withClass("IPM.Schedule.Meeting.Resp.Pos") != nil || withClass("IPM.Note") != nil {
		t.Fatal("non-meeting imported")
	}
	for i := range blob {
		if IncomingInvitation(tnefMail("application/ms-tnef", blob[:i])) != nil {
			t.Fatal("truncated at", i)
		}
	}
	blob[len(blob)-1] ^= 1
	if IncomingInvitation(tnefMail("application/ms-tnef", blob)) != nil {
		t.Fatal("checksum ignored")
	}
}

func TestTNEFEmbeddedCalendar(t *testing.T) {
	event := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:embedded\r\nDTSTAMP:20261001T010000Z\r\nDTSTART:20261027T090000Z\r\nDTEND:20261027T100000Z\r\nORGANIZER:mailto:organizer@outside.example\r\nATTENDEE:mailto:alice@example.com\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	stream := []byte{0x78, 0x9f, 0x3e, 0x22, 1, 0}
	attachment := append(tnefAttr(2, 0x69002, make([]byte, 14)), tnefAttr(2, 0x18010, []byte("invite.ICS\x00"))...)
	attachment = append(attachment, tnefAttr(2, 0x6800f, []byte(event))...)
	stream = append(stream, attachment...)
	if m := IncomingInvitation(tnefMail("application/ms-tnef", stream)); m == nil || m.UID != "embedded" {
		t.Fatal("calendar attachment lost")
	}
	if IncomingInvitation(tnefMail("application/ms-tnef", append(stream, attachment...))) != nil {
		t.Fatal("ambiguous calendars")
	}
}

func TestTNEFRecurrenceAndNativeID(t *testing.T) {
	raw := append([]byte("\x04\x00\x00\x00\x82\x00\xe0\x00\x74\xc5\xb7\x10\x1a\x82\xe0\x08"), make([]byte, 24)...)
	raw[19] = 12
	uid, detached := tnefUID(raw)
	if !detached || uid != "040000008200E00074C5B7101A82E008"+strings.Repeat("0", 48) {
		t.Fatal(uid)
	}
	first := time.Date(2026, 12, 24, 7, 0, 0, 0, time.UTC)
	minutes := uint32((first.Truncate(24*time.Hour).Unix() + 11644473600) / 60)
	b := []byte{4, 0x30, 4, 0x30, 0x0b, 0x20, 1, 0, 0, 0}
	for _, v := range []uint32{0, 1, 0, 16, 0x2022, 4, 1, 1, minutes + 7*1440, 0, minutes, minutes + 21*1440, 0x3006, 0x3009, 420, 480} {
		b = binary.LittleEndian.AppendUint32(b, v)
	}
	b = append(b, 0, 0)
	cal, _ := buildCalendar("REQUEST", Event{UID: "series", Start: &first})
	props := MasterEvent(cal).Props
	if !tnefRecurrence(cal, b, first, false, 0) || props.Get("RRULE").Value != "FREQ=WEEKLY;INTERVAL=1;BYDAY=TH;WKST=MO;COUNT=4" || props.Get("EXDATE").Value != "20261231T070000Z" {
		t.Fatal(props)
	}
	b[len(b)-2] = 1
	if tnefRecurrence(cal, b, first, false, 0) {
		t.Fatal("unsupported modified series flattened")
	}
}

func FuzzDecodeTNEF(f *testing.F) {
	f.Add([]byte{0x78, 0x9f, 0x3e, 0x22, 1, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		decodeTNEF(data)
		readTNEFProps(data)
	})
}
