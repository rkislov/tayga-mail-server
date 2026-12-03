package calutil

import (
	"fmt"
	"github.com/emersion/go-ical"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Frozen pre-optimization readers are independent compatibility oracles.
func legacyParseICS(data string) (ParseResult, error) {
	var out ParseResult
	cal, err := ical.NewDecoder(strings.NewReader(data)).Decode()
	if err != nil {
		// Fall back to line parser for minimal / hand-built ICS.
		return parseSimple(data), nil
	}
	if m, err := cal.Props.Text(ical.PropMethod); err == nil {
		out.Method = strings.ToUpper(m)
	}
	master := MasterEvent(cal)
	if master == nil {
		return out, nil
	}
	for _, event := range []ical.Event{{Component: master}} {
		out.source = data
		out.UID, _ = event.Props.Text(ical.PropUID)
		out.Summary, _ = event.Props.Text(ical.PropSummary)
		if prop := event.Props.Get("GEO"); prop != nil {
			out.Geo = prop.Value
		}
		out.Location, _ = event.Props.Text(ical.PropLocation)
		out.Description, _ = event.Props.Text(ical.PropDescription)
		out.Comment, _ = event.Props.Text(ical.PropComment)
		out.Status, _ = event.Props.Text(ical.PropStatus)
		if prop := event.Props.Get(ical.PropSequence); prop != nil {
			if n, err := prop.Int(); err == nil {
				out.Sequence = n
			} else {
				fmt.Sscanf(prop.Value, "%d", &out.Sequence)
			}
		}
		if prop := event.Props.Get(ical.PropDateTimeStart); prop != nil {
			out.AllDay = prop.Params.Get("VALUE") == "DATE" || len(prop.Value) == 8
		}
		if t, err := event.DateTimeStart(time.UTC); err == nil {
			out.Start = &t
		}
		if t, err := event.DateTimeEnd(time.UTC); err == nil {
			out.End = &t
		}
		if org := event.Props.Get(ical.PropOrganizer); org != nil {
			if u, err := url.Parse(org.Value); err == nil {
				out.Organizer.Email = emailFromURI(u)
			}
			out.Organizer.Name = org.Params.Get(ical.ParamCommonName)
			out.Organizer.ScheduleAgent = org.Params.Get("SCHEDULE-AGENT")
		}
		for _, prop := range event.Props.Values(ical.PropAttendee) {
			a := attendeeFromProp(prop)
			if a.Email != "" {
				out.Attendees = append(out.Attendees, a)
			}
		}
		for _, prop := range event.Props.Values(ical.PropAttach) {
			att := Attachment{
				Filename:    prop.Params.Get("FILENAME"),
				ContentType: prop.Params.Get(ical.ParamFormatType),
			}
			if u, err := prop.URI(); err == nil && u != nil {
				att.URI = u.String()
			} else {
				att.URI = prop.Value
			}
			if att.URI != "" {
				out.Attachments = append(out.Attachments, att)
			}
		}
		break
	}
	return out, nil
}
func legacyRecurrenceCalendar(data string) (*ical.Calendar, *ical.Component, error) {
	cal, err := ical.NewDecoder(strings.NewReader(data)).Decode()
	if err != nil {
		return nil, nil, err
	}
	master := MasterEvent(cal)
	if master == nil {
		return nil, nil, fmt.Errorf("VEVENT required")
	}
	uid, _ := master.Props.Text("UID")
	if uid == "" {
		return nil, nil, fmt.Errorf("event UID required")
	}
	if cal.Props.Get("VERSION") == nil {
		cal.Props.SetText("VERSION", "2.0")
	}
	if cal.Props.Get("PRODID") == nil {
		cal.Props.SetText("PRODID", ProdID)
	}
	masters := 0
	seen := map[string]bool{}
	for _, c := range cal.Children {
		if c.Name != "VEVENT" {
			continue
		}
		// Older imports can lack DTSTAMP. Use a stable value for their projected
		// representation; merely listing a calendar never rewrites stored data.
		if c.Props.Get("DTSTAMP") == nil {
			c.Props.SetDateTime("DTSTAMP", time.Unix(0, 0).UTC())
		}
		u, _ := c.Props.Text("UID")
		if u != uid {
			return nil, nil, fmt.Errorf("mixed event UIDs")
		}
		if p := c.Props.Get("RECURRENCE-ID"); p != nil {
			if p.Params.Get("RANGE") != "" {
				return nil, nil, fmt.Errorf("RANGE recurrence requires a calendar client")
			}
			t, err := p.DateTime(time.UTC)
			if err != nil {
				return nil, nil, err
			}
			key := recurrenceKey(t, dateProp(p))
			if seen[key] {
				return nil, nil, fmt.Errorf("duplicate recurrence exception")
			}
			seen[key] = true
			if master.Props.Get("RECURRENCE-ID") == nil && dateProp(p) != dateProp(master.Props.Get("DTSTART")) {
				return nil, nil, fmt.Errorf("recurrence value type mismatch")
			}
		} else {
			masters++
		}
	}
	if masters > 1 {
		return nil, nil, fmt.Errorf("multiple recurrence masters")
	}
	return cal, master, nil
}
func legacyReadRecurrence(data string) RecurrenceInfo {
	info := RecurrenceInfo{Rule: RecurrenceRule{Interval: 1}, Editable: false}
	cal, master, err := legacyRecurrenceCalendar(data)
	if err != nil {
		info.Reason = err.Error()
		return info
	}
	start, err := ruleStart(master)
	if err != nil {
		info.Reason = err.Error()
		return info
	}
	info.Timezone = master.Props.Get("DTSTART").Params.Get("TZID")
	if info.Timezone == "" {
		info.Timezone = "UTC"
		if !dateProp(master.Props.Get("DTSTART")) && !strings.HasSuffix(master.Props.Get("DTSTART").Value, "Z") {
			info.Timezone = "floating"
		}
	}
	for _, c := range cal.Children {
		if c.Name == "VEVENT" && c.Props.Get("RECURRENCE-ID") != nil {
			info.Exceptions++
		}
	}
	if master.Props.Get("RECURRENCE-ID") != nil {
		info.Reason = "detached occurrence has no series master"
		return info
	}
	p := master.Props.Get("RRULE")
	if p == nil {
		if master.Props.Get("RDATE") != nil || master.Props.Get("EXDATE") != nil {
			info.Reason = "separate recurrence dates require the original calendar client"
			return info
		}
		info.Editable = true
		return info
	}
	info.Raw = p.Value
	info.Reason = "complex recurrence must be edited in the original calendar client"
	if len(master.Props.Values("RRULE")) != 1 {
		return info
	}
	seen := map[string]bool{}
	month, position := 0, 0
	for _, part := range strings.Split(p.Value, ";") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 || seen[kv[0]] {
			return info
		}
		seen[kv[0]] = true
		switch kv[0] {
		case "FREQ":
			info.Rule.Frequency = kv[1]
		case "INTERVAL":
			info.Rule.Interval, err = strconv.Atoi(kv[1])
		case "BYDAY":
			info.Rule.Weekdays = strings.Split(kv[1], ",")
			if len(info.Rule.Weekdays) == 1 && len(kv[1]) > 2 {
				info.Rule.WeekOrdinal, err = strconv.Atoi(kv[1][:len(kv[1])-2])
				info.Rule.Weekdays[0] = kv[1][len(kv[1])-2:]
				if info.Rule.WeekOrdinal == 0 {
					return info
				}
			}
		case "BYMONTHDAY":
			info.Rule.MonthDay, err = strconv.Atoi(kv[1])
			if info.Rule.MonthDay == 0 {
				return info
			}
		case "BYMONTH":
			month, err = strconv.Atoi(kv[1])
		case "BYSETPOS":
			position, err = strconv.Atoi(kv[1])
			if position == 0 {
				return info
			}
		case "WKST":
			if kv[1] != "MO" {
				return info
			}
		case "COUNT":
			info.Rule.Count, err = strconv.Atoi(kv[1])
			if info.Rule.Count < 1 {
				return info
			}
		case "UNTIL":
			u := ical.NewProp("DTSTART")
			u.Value = kv[1]
			if dateProp(u) != dateProp(master.Props.Get("DTSTART")) {
				return info
			}
			if dateProp(master.Props.Get("DTSTART")) {
				u.Params.Set("VALUE", "DATE")
			}
			var end time.Time
			end, err = u.DateTime(start.Location())
			if err == nil {
				local := end.In(start.Location())
				// A cutoff before the event's wall-clock time excludes that day.
				if !dateProp(u) && local.Format("150405") < start.Format("150405") {
					local = local.AddDate(0, 0, -1)
				}
				info.Rule.Until = local.Format("2006-01-02")
			}
		default:
			return info
		}
		if err != nil {
			return info
		}
	}
	if !seen["FREQ"] || seen["COUNT"] && seen["UNTIL"] {
		return info
	}
	if seen["BYMONTH"] && (info.Rule.Frequency != "YEARLY" || month != int(start.Month())) {
		return info
	}
	if seen["BYSETPOS"] {
		if info.Rule.WeekOrdinal != 0 || len(info.Rule.Weekdays) != 1 || info.Rule.Frequency != "MONTHLY" && info.Rule.Frequency != "YEARLY" {
			return info
		}
		info.Rule.WeekOrdinal = position
	}
	if info.Rule.Frequency == "YEARLY" && (info.Rule.WeekOrdinal != 0 || info.Rule.MonthDay != 0) && !seen["BYMONTH"] {
		return info // selector spans the year; do not turn it into a month rule
	}
	if _, err = buildRule(info.Rule, master); err != nil {
		return info
	}
	info.Editable = true
	info.Reason = ""
	return info
}

func legacyRecurrenceExceptions(data string) ([]RecurrenceException, error) {
	cal, master, err := legacyRecurrenceCalendar(data)
	if err != nil {
		return nil, err
	}
	start, err := ruleStart(master)
	if err != nil {
		return nil, err
	}
	entries := map[string]RecurrenceException{}
	for _, p := range master.Props.Values("EXDATE") {
		for _, value := range strings.Split(p.Value, ",") {
			p.Value = value
			t, e := p.DateTime(start.Location())
			if e != nil {
				return nil, e
			}
			id := recurrenceKey(t, dateProp(&p))
			entries[id] = RecurrenceException{ID: id, Original: t, Cancelled: true}
		}
	}
	for _, c := range cal.Children {
		p := c.Props.Get("RECURRENCE-ID")
		if c.Name != "VEVENT" || p == nil {
			continue
		}
		t, e := p.DateTime(start.Location())
		if e != nil {
			return nil, e
		}
		id := recurrenceKey(t, dateProp(p))
		instance, e := occurrenceFrom(cal, c, id)
		if e != nil {
			return nil, e
		}
		entries[id] = RecurrenceException{ID: id, Original: t, Cancelled: strings.EqualFold(instance.Status, "CANCELLED"), Occurrence: instance}
	}
	var out []RecurrenceException
	for _, e := range entries {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Original.Before(out[j].Original) })
	return out, nil
}

func TestDecodedICSAndRecurrenceReuseMatchPrevious(t *testing.T) {
	base := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:decoded\r\nDTSTART:20260301T090000Z\r\nDTEND:20260301T100000Z\r\nSUMMARY:Unicode Ж & plan\r\nDESCRIPTION:First\\nsecond\\,third\r\nORGANIZER:mailto:owner@example.test\r\nATTENDEE;PARTSTAT=DECLINED:mailto:guest@example.test\r\nRRULE:FREQ=DAILY;COUNT=5\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	fixtures := []string{base, "UID:minimal\nSUMMARY:Fallback\n", "bad\x00\xff", "BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n", strings.Replace(base, "UID:decoded\r\n", "", 1), strings.Replace(base, "DTSTART:20260301T090000Z\r\n", "", 1)}
	for _, rule := range []string{"FREQ=WEEKLY;BYDAY=MO,WE;COUNT=5", "FREQ=MONTHLY;BYDAY=-1MO;COUNT=4", "FREQ=YEARLY;COUNT=3", "FREQ=DAILY;UNTIL=20250201T090000Z", "FREQ=HOURLY;COUNT=4", "FREQ=DAILY;COUNT=0", "FREQ=DAILY;BYSECOND=5", "FREQ=DAILY;COUNT=4;COUNT=5"} {
		fixtures = append(fixtures, strings.Replace(base, "FREQ=DAILY;COUNT=5", rule, 1))
	}
	for _, zone := range []string{"America/New_York", "Europe/Berlin", "Asia/Kolkata", "Australia/Lord_Howe"} {
		v, e := SetClientTimezone(base, zone)
		if e != nil {
			t.Fatal(e)
		}
		fixtures = append(fixtures, v)
	}
	allDay := strings.ReplaceAll(strings.ReplaceAll(base, "DTSTART:20260301T090000Z", "DTSTART;VALUE=DATE:20260301"), "DTEND:20260301T100000Z", "DTEND;VALUE=DATE:20260302")
	fixtures = append(fixtures, allDay)
	for _, value := range []string{base, allDay} {
		id, e := RecurrenceIDAtIndex(value, 2)
		if e != nil {
			t.Fatal(e)
		}
		cancelled, _, _, e := ChangeOccurrence(value, id, OccurrenceChange{Cancel: true})
		if e != nil {
			t.Fatal(e)
		}
		fixtures = append(fixtures, cancelled)
		summary := "Edited Ж"
		changed, _, _, e := ChangeOccurrence(value, id, OccurrenceChange{Summary: &summary})
		if e != nil {
			t.Fatal(e)
		}
		fixtures = append(fixtures, changed)
	}
	fixtures = append(fixtures, strings.Replace(base, "RRULE:", "RDATE:20260310T090000Z\r\nRRULE:", 1))
	detached := "BEGIN:VEVENT\r\nUID:decoded\r\nRECURRENCE-ID:20260302T090000Z\r\nDTSTART:20260302T110000Z\r\nDTEND:20260302T120000Z\r\nSUMMARY:Moved\r\nEND:VEVENT\r\n"
	for _, part := range []string{detached, detached + detached, strings.Replace(detached, "UID:decoded", "UID:foreign", 1), strings.Replace(detached, "RECURRENCE-ID:", "RECURRENCE-ID;RANGE=THISANDFUTURE:", 1), strings.Replace(detached, "RECURRENCE-ID:20260302T090000Z", "RECURRENCE-ID;VALUE=DATE:20260302", 1)} {
		fixtures = append(fixtures, strings.Replace(base, "END:VCALENDAR", part+"END:VCALENDAR", 1))
	}
	for i, data := range fixtures {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			want, oldErr := legacyParseICS(data)
			got, e := ParseICS(data)
			if !reflect.DeepEqual(got, want) || fmt.Sprint(e) != fmt.Sprint(oldErr) {
				t.Fatalf("tolerant parse differs: %v / %v", e, oldErr)
			}
			cal, p, decodeErr := DecodeICS(data)
			if !reflect.DeepEqual(p, want) {
				t.Fatal("decoded core differs")
			}
			if decodeErr != nil {
				if cal != nil {
					t.Fatal("invalid calendar retained")
				}
				return
			}
			infoWant := legacyReadRecurrence(data)
			exceptionsWant, oldErr := legacyRecurrenceExceptions(data)
			for n := 0; n < 3; n++ {
				info := ReadRecurrenceCalendar(cal)
				exceptions, e := RecurrenceExceptionsCalendar(cal)
				if !reflect.DeepEqual(info, infoWant) {
					t.Fatalf("info differs: %#v / %#v", info, infoWant)
				}
				if !reflect.DeepEqual(exceptions, exceptionsWant) || fmt.Sprint(e) != fmt.Sprint(oldErr) {
					t.Fatalf("exceptions differ: %v / %v", e, oldErr)
				}
			}
			if current := ReadRecurrence(data); !reflect.DeepEqual(current, infoWant) {
				t.Fatal("string wrapper changed")
			}
		})
	}
}
