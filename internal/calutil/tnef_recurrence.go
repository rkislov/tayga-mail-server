// SPDX-License-Identifier: Apache-2.0
package calutil

import (
	"fmt"
	"strings"
	"time"

	"github.com/emersion/go-ical"
)

// MS-OXOCAL 2.2.1.44. Translate Gregorian patterns and deleted dates.
// An inline modified occurrence requires ExceptionInfo and is never silently
// flattened into a normal occurrence. Such series need the iCalendar part.
func tnefRecurrence(props ical.Props, data []byte, start time.Time, allDay bool) bool {
	r := tnefReader{data: data}
	if r.u16() != 0x3004 || r.u16() != 0x3004 {
		return false
	}
	freq, pattern, calendar := r.u16(), r.u16(), r.u16()
	if calendar > 1 {
		return false
	}
	r.u32() // FirstDateTime
	period := r.u32()
	if period <= 0 || r.u32() != 0 {
		return false
	}
	days := []string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}
	var rule string
	switch freq {
	case 0x200a:
		if pattern != 0 || period%1440 != 0 {
			return false
		}
		period /= 1440
		rule = "FREQ=DAILY"
	case 0x200b:
		if pattern != 1 {
			return false
		}
		rule = "FREQ=WEEKLY"
	case 0x200c, 0x200d:
		if pattern != 2 && pattern != 3 && pattern != 4 {
			return false
		}
		rule = "FREQ=MONTHLY"
		if freq == 0x200d {
			if period%12 != 0 {
				return false
			}
			period /= 12
			rule = fmt.Sprintf("FREQ=YEARLY;BYMONTH=%d", start.Month())
		}
	default:
		return false
	}
	if period < 1 || period > 999 {
		return false
	}
	rule += fmt.Sprintf(";INTERVAL=%d", period)
	switch pattern {
	case 1, 3:
		mask := r.u32()
		if mask < 1 || mask > 127 {
			return false
		}
		var list []string
		for i, d := range days {
			if mask&(1<<i) != 0 {
				list = append(list, d)
			}
		}
		rule += ";BYDAY=" + strings.Join(list, ",")
		if pattern == 3 {
			pos := r.u32()
			if pos < 1 || pos > 5 {
				return false
			}
			if pos == 5 {
				pos = -1
			}
			rule += fmt.Sprintf(";BYSETPOS=%d", pos)
		}
	case 2, 4:
		day := r.u32()
		if pattern == 4 {
			day = -1
		} else if day < 1 || day > 31 {
			return false
		}
		rule += fmt.Sprintf(";BYMONTHDAY=%d", day)
	}
	end, count, first := r.u32(), r.u32(), r.u32()
	if first < 0 || first >= len(days) {
		return false
	}
	if pattern == 1 {
		rule += ";WKST=" + days[first]
	}
	date := func(minutes int) time.Time {
		d := time.Unix(int64(minutes)*60-11644473600, 0).UTC()
		return time.Date(d.Year(), d.Month(), d.Day(), start.Hour(), start.Minute(), start.Second(), 0, start.Location())
	}
	deleted := r.u32()
	if deleted < 0 || deleted > 4096 {
		return false
	}
	for i := 0; i < deleted; i++ {
		v := r.u32()
		if v%1440 != 0 {
			return false
		}
		p := ical.NewProp("EXDATE")
		if allDay {
			p.SetDate(date(v))
		} else {
			p.SetDateTime(date(v))
		}
		props.Add(p)
	}
	if r.u32() != 0 { // ModifiedInstanceCount
		return false
	}
	firstDate, lastDate := r.u32(), r.u32()
	if r.bad || date(firstDate).Format("20060102") != start.Format("20060102") {
		return false
	}
	switch uint32(end) {
	case 0x2021:
		last := date(lastDate)
		if last.Before(start) {
			return false
		}
		if allDay {
			rule += ";UNTIL=" + last.Format("20060102")
		} else {
			rule += ";UNTIL=" + last.UTC().Format("20060102T150405Z")
		}
	case 0x2022:
		if count < 1 || count > 100000 {
			return false
		}
		rule += fmt.Sprintf(";COUNT=%d", count)
	case 0x2023, 0xffffffff:
	default:
		return false
	}
	if r.u32() != 0x3006 || r.u32() < 0x3006 {
		return false
	}
	r.take(8) // start/end offsets
	if r.u16() != 0 || r.bad {
		return false
	}
	props.Set(&ical.Prop{Name: "RRULE", Value: rule})
	return true
}
