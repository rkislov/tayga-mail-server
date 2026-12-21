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
	"unicode/utf16"
)

// Insert an AppointmentRecur property into the Outlook mail fixture. Includes
// one deletion, one move to another day, and one time-only exception.
func outlookSeriesMail(t *testing.T, version uint32, truncate bool) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/external-tnef.eml")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(string(raw), "\n\n")
	blob, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		t.Fatal(err)
	}
	idx := bytes.Index(blob, []byte{1, 3, 144, 6, 0})
	if idx < 0 {
		t.Fatal("missing property block")
	}
	props := bytes.Clone(blob[idx+9 : len(blob)-2])
	binary.LittleEndian.PutUint32(props, binary.LittleEndian.Uint32(props)+1)
	start := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	day := uint32((start.Unix() + 11644473600) / 60)
	week := uint32(7 * 1440)
	move := day + week + 1440
	b := []byte{4, 0x30, 4, 0x30, 0x0b, 0x20, 1, 0, 0, 0}
	put := func(vals ...uint32) {
		for _, n := range vals {
			b = binary.LittleEndian.AppendUint32(b, n)
		}
	}
	word := func(n int) { b = binary.LittleEndian.AppendUint16(b, uint16(n)) }
	wide := func(s string) {
		units := utf16.Encode([]rune(s))
		word(len(units))
		for _, unit := range units {
			word(int(unit))
		}
	}
	put(0, 1, 0, 16, 0x2022, 5, 1, 3, day+week, day+2*week, day+3*week, 2, move, day+3*week, day, day+4*week, 0x3006, version, 420, 480)
	word(2)
	dates := []uint32{move + 600, move + 690, day + week + 420}
	put(dates...)
	word(0x31)
	word(2)
	word(1)
	b = append(b, '?')
	word(2)
	word(1)
	b = append(b, '?')
	put(0)
	put(day+3*week+510, day+3*week+555, day+3*week+420)
	word(0)
	put(0)
	if version >= 0x3009 {
		put(4, 0)
	}
	put(0)
	put(dates...)
	wide("Сдвиг 📆")
	wide("Зал Б")
	put(0)
	if version >= 0x3009 {
		put(4, 0)
	}
	put(0, 0)
	if truncate {
		b = b[:len(b)-7]
	}
	props = append(props, 2, 1, 120, 128)
	props = append(props, []byte("\x02\x20\x06\x00\x00\x00\x00\x00\xc0\x00\x00\x00\x00\x00\x00\x46")...)
	for _, n := range []uint32{0, 0x8216, 1, uint32(len(b))} {
		props = binary.LittleEndian.AppendUint32(props, n)
	}
	props = append(props, b...)
	for len(props)%4 != 0 {
		props = append(props, 0)
	}
	return tnefMail("application/ms-tnef", append(blob[:idx], tnefAttr(1, 0x69003, props)...))
}

func TestOutlookModifiedInstances(t *testing.T) {
	for _, v := range []uint32{0x3008, 0x3009} {
		m := IncomingInvitation(outlookSeriesMail(t, v, false))
		if m == nil {
			t.Fatalf("missing series v%x", v)
		}
		data, err := m.Apply("", "alice@example.com", "NEEDS-ACTION")
		if err != nil {
			t.Fatal(err)
		}
		from := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
		instances, err := ExpandOccurrences(data, from, from.AddDate(0, 2, 0))
		if err != nil || len(instances) != 4 {
			t.Fatal(err, len(instances), data)
		}
		moved := instances[1]
		if moved.RecurrenceID != "2026-12-31T07:00:00Z" || moved.Start.Format(time.RFC3339) != "2027-01-01T10:00:00Z" || moved.Summary != "Сдвиг 📆" || moved.Location != "Зал Б" || !moved.Transparent || instances[2].Start.Minute() != 30 || instances[2].End.Sub(*instances[2].Start) != 45*time.Minute {
			t.Fatal(data)
		}
		if IncomingInvitation(outlookSeriesMail(t, v, true)) != nil {
			t.Fatal("truncated exception accepted")
		}
	}
}
