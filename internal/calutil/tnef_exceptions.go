// SPDX-License-Identifier: Apache-2.0
package calutil

import (
	"time"

	"github.com/emersion/go-ical"
)

// MS-OXOCAL 2.2.1.44.2 and .4 encode all legacy records first, followed
// by the extended (UTF-16) records in the same order.
type tnefException struct {
	start, end, original, flags int
	subject, location           string
	busy, subtype, meeting      int
}

func (r *tnefReader) exceptionString(cp int) string {
	inclusive, n := r.u16(), r.u16()
	if inclusive != n+1 {
		r.bad = true
		return ""
	}
	return tnefText(tnefValue{0x1e, r.take(n)}, cp)
}
func (r *tnefReader) exceptionWide() string {
	raw := r.take(2 * r.u16())
	text := tnefText(tnefValue{0x1f, raw}, 0)
	if len(raw) > 0 && text == "" {
		r.bad = true
	}
	return text
}

func (e *tnefException) read(r *tnefReader, cp int) {
	e.start, e.end, e.original = r.u32(), r.u32(), r.u32()
	e.flags = r.u16()
	if e.flags & ^0x3ff != 0 || e.start < 0 || e.end <= e.start || e.original < 0 {
		r.bad = true
		return
	}
	if e.flags&1 != 0 {
		e.subject = r.exceptionString(cp)
	}
	if e.flags&2 != 0 {
		e.meeting = r.u32()
	}
	if e.flags&4 != 0 {
		r.u32()
	} // never import remote reminder actions
	if e.flags&8 != 0 {
		r.u32()
	}
	if e.flags&16 != 0 {
		e.location = r.exceptionString(cp)
	}
	if e.flags&32 != 0 {
		e.busy = r.u32()
	}
	if e.flags&64 != 0 {
		r.u32()
	}
	if e.flags&128 != 0 {
		e.subtype = r.u32()
	}
	if e.flags&256 != 0 {
		r.u32()
	}
}
func (e *tnefException) extended(r *tnefReader, version int) {
	if version >= 0x3009 {
		n := r.u32()
		if n < 4 {
			r.bad = true
			return
		}
		r.take(n)
	}
	r.take(r.u32())
	if e.flags&0x11 == 0 {
		return
	}
	if r.u32() != e.start || r.u32() != e.end || r.u32() != e.original {
		r.bad = true
		return
	}
	if e.flags&1 != 0 {
		e.subject = r.exceptionWide()
	}
	if e.flags&16 != 0 {
		e.location = r.exceptionWide()
	}
	r.take(r.u32())
}

func decodeTNEFExceptions(r *tnefReader, version, cp int, cal *ical.Calendar, start time.Time, allDay bool, count int, deleted map[int]bool, changed map[int]int) bool {
	master := MasterEvent(cal)
	// Bound the total cost of copying large descriptions and attendee lists.
	wire, err := encode(cal)
	if err != nil || int64(count)*int64(len(wire)) > 1<<20 {
		return false
	}
	entries := make([]tnefException, count)
	for i := range entries {
		e := &entries[i]
		e.read(r, cp)
		original, moved := e.original/1440*1440, e.start/1440*1440
		if r.bad || !deleted[original] || changed[moved] <= 0 {
			return false
		}
		delete(deleted, original)
		changed[moved]--
	}
	r.take(r.u32())
	local := func(minutes int) time.Time {
		d := time.Unix(int64(minutes)*60-11644473600, 0).UTC()
		return time.Date(d.Year(), d.Month(), d.Day(), d.Hour(), d.Minute(), 0, 0, start.Location())
	}
	for i := range entries {
		e := &entries[i]
		e.extended(r, version)
		if r.bad {
			return false
		}
		original, at, until := local(e.original), local(e.start), local(e.end)
		if !until.After(at) || original.Before(start) {
			return false
		}
		instance, err := generatedOccurrence(cal, master, original, until)
		if err != nil {
			return false
		}
		p := instance.Props
		date := allDay
		if e.flags&128 != 0 {
			date = e.subtype != 0
		}
		if date {
			if e.start%1440 != 0 || e.end%1440 != 0 {
				return false
			}
			p.SetDate("DTSTART", at)
			p.SetDate("DTEND", until)
		} else {
			p.SetDateTime("DTSTART", at)
			p.SetDateTime("DTEND", until)
		}
		if e.flags&1 != 0 {
			p.SetText("SUMMARY", e.subject)
		}
		if e.flags&16 != 0 {
			p.SetText("LOCATION", e.location)
		}
		if e.flags&32 != 0 {
			if e.busy == 0 {
				p.SetText("TRANSP", "TRANSPARENT")
			} else {
				p.SetText("TRANSP", "OPAQUE")
			}
			if e.busy == 1 {
				p.SetText("STATUS", "TENTATIVE")
			}
		}
		if e.meeting&4 != 0 {
			p.SetText("STATUS", "CANCELLED")
		}
		cal.Children = append(cal.Children, instance)
	}
	r.take(r.u32())
	return !r.bad && len(r.data) == 0
}
