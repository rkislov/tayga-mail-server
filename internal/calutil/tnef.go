// SPDX-License-Identifier: Apache-2.0
package calutil

import (
	"bytes"
	"encoding/binary"
	"io"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/emersion/go-message/charset"
)

// MS-OXTNEF 2.1.3. Only read meeting metadata and directly attached
// calendars. Never expand nested messages, RTF, or arbitrary OLE objects.
const maxTNEF = 8 << 20

func IsTNEFPart(media, name string) bool {
	switch strings.ToLower(media) {
	case "application/ms-tnef", "application/vnd.ms-tnef", "application/x-ms-tnef":
		return true
	case "application/octet-stream", "":
		return strings.EqualFold(strings.TrimSpace(name), "winmail.dat")
	}
	return false
}

type tnefReader struct {
	data []byte
	bad  bool
}

func (r *tnefReader) take(n int) []byte {
	if r.bad || n < 0 || n > len(r.data) {
		r.bad = true
		return nil
	}
	v := r.data[:n]
	r.data = r.data[n:]
	return v
}
func (r *tnefReader) u16() int {
	if b := r.take(2); b != nil {
		return int(binary.LittleEndian.Uint16(b))
	}
	return 0
}
func (r *tnefReader) u32() int {
	if b := r.take(4); b != nil {
		return int(binary.LittleEndian.Uint32(b))
	}
	return 0
}
func (r *tnefReader) padded() []byte {
	n := r.u32()
	b := r.take(n)
	r.take((-n) & 3)
	return b
}

type tnefValue struct {
	typ int
	raw []byte
}
type tnefProperties map[int]tnefValue

// The wire IDs of named properties are assigned by the sender's store.
// Keep their property sets distinct even when the numeric LIDs collide.
const (
	meetingSet     = 1 << 16
	appointmentSet = 2 << 16
	commonSet      = 3 << 16
)

func (r *tnefReader) propertyID() int {
	id := r.u16()
	if id < 0x8000 {
		return id
	}
	guid := string(r.take(16))
	switch r.u32() {
	case 0:
		lid := r.u32()
		if lid > 0xffff {
			return -1
		}
		switch guid {
		case "\x90\xda\xd8\x6e\x0b\x45\x1b\x10\x98\xda\x00\xaa\x00\x3f\x13\x05":
			return meetingSet + lid
		case "\x02\x20\x06\x00\x00\x00\x00\x00\xc0\x00\x00\x00\x00\x00\x00\x46":
			return appointmentSet + lid
		case "\x08\x20\x06\x00\x00\x00\x00\x00\xc0\x00\x00\x00\x00\x00\x00\x46":
			return commonSet + lid
		}
	case 1:
		r.padded() // string-named property
	default:
		r.bad = true
	}
	return -1
}

func readTNEFProps(data []byte) tnefProperties {
	r := tnefReader{data: data}
	count := r.u32()
	if count < 0 || count > 4096 {
		return nil
	}
	props := tnefProperties{}
	for i := 0; i < count && !r.bad; i++ {
		typ, id := r.u16(), r.propertyID()
		multi := typ&0x1000 != 0
		typ &^= 0x1000
		width := 0
		switch typ {
		case 0x02, 0x03, 0x04, 0x0a, 0x0b:
			width = 4
		case 0x05, 0x06, 0x07, 0x14, 0x40:
			width = 8
		case 0x48:
			width = 16
		case 0x0d, 0x1e, 0x1f, 0x102: // variable
		default:
			return nil
		}
		n := 1
		if multi || width == 0 {
			n = r.u32()
		}
		if n < 0 || n > 4096 || (!multi && n != 1) {
			return nil
		}
		var v []byte
		for j := 0; j < n && !r.bad; j++ {
			if width == 0 {
				v = r.padded()
			} else {
				v = r.take(width)
			}
		}
		if multi || id < 0 {
			continue
		}
		if old, ok := props[id]; ok && (old.typ != typ || !bytes.Equal(old.raw, v)) {
			return nil
		}
		props[id] = tnefValue{typ, v}
	}
	if r.bad || len(r.data) != 0 {
		return nil
	}
	return props
}

func (p tnefProperties) number(id int) int {
	v := p[id]
	if v.typ != 3 && v.typ != 11 {
		return 0
	}
	if v.typ == 11 {
		return int(binary.LittleEndian.Uint16(v.raw))
	}
	return int(binary.LittleEndian.Uint32(v.raw))
}
func (p tnefProperties) binary(id int) []byte {
	if p[id].typ == 0x102 {
		return p[id].raw
	}
	return nil
}
func tnefText(v tnefValue, cp int) string {
	if len(v.raw) > 1<<20 {
		return ""
	}
	var s string
	switch v.typ {
	case 0x1f:
		if len(v.raw)%2 != 0 {
			return ""
		}
		buf := make([]uint16, len(v.raw)/2)
		for i := range buf {
			buf[i] = binary.LittleEndian.Uint16(v.raw[2*i:])
		}
		s = string(utf16.Decode(buf))
	case 0x1e:
		if cp == 65001 || cp == 0 && utf8.Valid(v.raw) {
			s = string(v.raw)
		} else {
			if cp == 0 {
				cp = 1252
			}
			reader, err := charset.Reader("windows-"+strconv.Itoa(cp), bytes.NewReader(v.raw))
			if err != nil {
				return ""
			}
			b, err := io.ReadAll(reader)
			if err != nil {
				return ""
			}
			s = string(b)
		}
	}
	s = strings.TrimRight(s, "\x00")
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return ""
	}
	return s
}

type tnefMessage struct {
	props          tnefProperties
	class, subject string
	codepage       int
	ics            []byte
}

func decodeTNEF(data []byte) *tnefMessage {
	if len(data) > maxTNEF {
		return nil
	}
	r := tnefReader{data: data}
	if r.u32() != 0x223e9f78 {
		return nil
	}
	r.take(2) // legacy key
	m := &tnefMessage{}
	var name, media string
	var body []byte
	finish := func() bool {
		if IsSchedulingPart(media, name) {
			if len(body) == 0 || len(body) > 1<<20 || m.ics != nil || !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
				return false
			}
			m.ics = body
		}
		name, media, body = "", "", nil
		return true
	}
	for n := 0; len(r.data) > 0; n++ {
		level := r.take(1)
		id := r.u16()
		r.take(2) // legacy attribute type
		raw := r.take(r.u32())
		check := r.u16()
		if n >= 4096 || r.bad || (level[0] != 1 && level[0] != 2) {
			return nil
		}
		var sum uint16
		for _, b := range raw {
			sum += uint16(b)
		}
		if int(sum) != check {
			return nil
		}
		if level[0] == 1 {
			switch id {
			case 0x9007:
				if len(raw) < 4 {
					return nil
				}
				m.codepage = int(binary.LittleEndian.Uint32(raw))
			case 0x8008:
				if m.class != "" {
					return nil
				}
				m.class = tnefText(tnefValue{0x1e, raw}, m.codepage)
			case 0x8004:
				m.subject = tnefText(tnefValue{0x1e, raw}, m.codepage)
			case 0x9003:
				if m.props != nil {
					return nil
				}
				m.props = readTNEFProps(raw)
				if m.props == nil {
					return nil
				}
			}
			continue
		}
		switch id {
		case 0x9002:
			if !finish() {
				return nil
			}
		case 0x8010:
			name = tnefText(tnefValue{0x1e, raw}, m.codepage)
		case 0x800f:
			if body != nil {
				return nil
			}
			body = raw
		case 0x9005:
			p := readTNEFProps(raw)
			if p == nil {
				return nil
			}
			if long := tnefText(p[0x3707], m.codepage); long != "" {
				name = long
			} else if name == "" {
				name = tnefText(p[0x3704], m.codepage)
			}
			media, _, _ = strings.Cut(tnefText(p[0x370e], m.codepage), ";")
			if b := p.binary(0x3701); b != nil {
				if body != nil && !bytes.Equal(body, b) {
					return nil
				}
				body = b
			}
		}
	}
	if r.bad || !finish() {
		return nil
	}
	return m
}
