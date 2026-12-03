package flowsync

import (
	"context"
	"encoding/base64"
	"fmt"
	"github.com/emersion/go-ical"
	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/storage"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Frozen pre-optimization readers retain wire behavior and rejection rules.
func legacyRecurrenceComponent(data string) (*ical.Calendar, *ical.Component, time.Time, error) {
	cal, err := ical.NewDecoder(strings.NewReader(data)).Decode()
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	m := calutil.MasterEvent(cal)
	if m == nil {
		return nil, nil, time.Time{}, fmt.Errorf("VEVENT required")
	}
	event := ical.Event{Component: m}
	start, err := event.DateTimeStart(time.UTC)
	return cal, m, start, err
}
func legacyRecurrencePattern(data string) (*calendarPattern, error) {
	_, m, start, err := legacyRecurrenceComponent(data)
	if err != nil {
		return nil, err
	}
	if m.Props.Get("RDATE") != nil {
		return nil, fmt.Errorf("RDATE-only/additional dates have no Exchange recurrence pattern")
	}
	prop := m.Props.Get("RRULE")
	if prop == nil {
		return nil, nil
	}
	if len(m.Props.Values("RRULE")) != 1 {
		return nil, fmt.Errorf("multiple rules")
	}
	p := &calendarPattern{Interval: 1, WeekStart: "MO"}
	parts := map[string]string{}
	for _, part := range strings.Split(prop.Value, ";") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 || parts[kv[0]] != "" {
			return nil, fmt.Errorf("invalid recurrence")
		}
		parts[kv[0]] = kv[1]
	}
	for key, value := range parts {
		switch key {
		case "FREQ":
			p.Frequency = value
		case "INTERVAL":
			p.Interval, err = patternInt(value, 1, 99)
		case "COUNT":
			p.Count, err = patternInt(value, 1, 65535)
		case "UNTIL":
			u := ical.NewProp("DTSTART")
			u.Value = value
			var v time.Time
			v, err = u.DateTime(start.Location())
			p.Until = &v
		case "BYMONTH":
			p.Month, err = patternInt(value, 1, 12)
		case "BYMONTHDAY":
			if value == "-1" {
				p.Day = -1
			} else if strings.Contains(value, ",") {
				values := strings.Split(value, ",")
				if len(values) < 2 || len(values) > 4 {
					return nil, fmt.Errorf("unsupported month days")
				}
				for i, v := range values {
					if v != strconv.Itoa(28+i) {
						return nil, fmt.Errorf("unsupported month days")
					}
				}
				p.ClampDay = 27 + len(values)
			} else {
				p.Day, err = patternInt(value, 1, 31)
			}
		case "BYDAY":
			p.Days = strings.Split(value, ",")
			if len(p.Days) == 1 && len(value) > 2 {
				p.Ordinal, err = strconv.Atoi(value[:len(value)-2])
				p.Days[0] = value[len(value)-2:]
			}
		case "BYSETPOS": // evaluated after BYDAY (RRULE order is irrelevant)
		case "WKST":
			if dayIndex(value) < 0 {
				return nil, fmt.Errorf("invalid week start")
			}
			p.WeekStart = value
		default:
			return nil, fmt.Errorf("unsupported recurrence field %s", key)
		}
		if err != nil {
			return nil, err
		}
	}
	if value := parts["BYSETPOS"]; value != "" {
		if p.Ordinal != 0 {
			return nil, fmt.Errorf("combined ordinal selectors")
		}
		p.Ordinal, err = strconv.Atoi(value)
		if err != nil {
			return nil, err
		}
	}
	if p.ClampDay > 0 {
		if p.Ordinal != -1 || len(p.Days) > 0 {
			return nil, fmt.Errorf("unsupported clamped date")
		}
		p.Ordinal = 0
	}
	if p.Count > 0 && p.Until != nil {
		return nil, fmt.Errorf("count and until")
	}
	seen := map[string]bool{}
	for _, day := range p.Days {
		if dayIndex(day) < 0 || seen[day] {
			return nil, fmt.Errorf("invalid weekday")
		}
		seen[day] = true
	}
	switch p.Frequency {
	case "DAILY":
		if len(p.Days) > 0 || p.Day != 0 || p.Month != 0 || p.Ordinal != 0 || p.ClampDay != 0 {
			return nil, fmt.Errorf("unsupported daily selectors")
		}
	case "WEEKLY":
		if p.Day != 0 || p.Ordinal != 0 || p.Month != 0 || p.ClampDay != 0 {
			return nil, fmt.Errorf("unsupported weekly selectors")
		}
		if len(p.Days) == 0 {
			p.Days = []string{calendarDays[start.Weekday()]}
		}
	case "MONTHLY", "YEARLY":
		if p.Frequency == "YEARLY" {
			if p.Month == 0 {
				if p.Ordinal != 0 || p.Day != 0 || p.ClampDay != 0 {
					return nil, fmt.Errorf("year-wide selectors")
				}
				p.Month = int(start.Month())
			}
		} else if p.Month != 0 {
			return nil, fmt.Errorf("monthly month filter")
		}
		if p.Ordinal != 0 {
			if p.Ordinal < -1 || p.Ordinal > 4 || len(p.Days) == 0 || p.Day != 0 {
				return nil, fmt.Errorf("unrepresentable ordinal")
			}
		}
		if p.Ordinal == 0 && len(p.Days) > 0 {
			return nil, fmt.Errorf("missing ordinal")
		}
		if p.Ordinal == 0 && p.Day == 0 && p.ClampDay == 0 {
			p.Day = start.Day()
		}
	default:
		return nil, fmt.Errorf("unsupported recurrence frequency")
	}
	return p, nil
}

func legacyRecurrenceXML(ctx context.Context, data, viewer string) (string, error) {
	p, err := legacyRecurrencePattern(data)
	if err != nil {
		return "", err
	}
	if p == nil {
		return "", nil
	}
	if p.Count > 999 {
		return "", fmt.Errorf("EAS supports at most 999 occurrences")
	}
	if err := validateExchangeDate(p); err != nil {
		return "", err
	}

	_, _, start, err := legacyRecurrenceComponent(data)
	if err != nil {
		return "", err
	}
	zone := calutil.ReadRecurrence(data).Timezone
	if zone == "" || zone == "floating" {
		zone = "UTC"
	}
	tzi, err := calendarTZI(zone, start.Year())
	if err != nil {
		return "", err
	}
	var b strings.Builder
	field := func(k, v string) {
		fmt.Fprintf(&b, `<Calendar:%s xmlns:Calendar="Calendar:">%s</Calendar:%s>`, k, xmlEscape(v), k)
	}
	field("Timezone", base64.StdEncoding.EncodeToString(tzi))
	b.WriteString(`<Calendar:Recurrence xmlns:Calendar="Calendar:">`)
	typ := map[string]int{"DAILY": 0, "WEEKLY": 1, "MONTHLY": 2, "YEARLY": 5}[p.Frequency]
	days := p.Days
	ordinal := p.Ordinal
	if p.Day == -1 {
		ordinal = -1
		days = calendarDays
	}
	if ordinal != 0 {
		typ++
	}
	field("Type", strconv.Itoa(typ))
	field("Interval", strconv.Itoa(p.Interval))
	if p.Count > 0 {
		field("Occurrences", strconv.Itoa(p.Count))
	}
	if p.Until != nil {
		// Legacy imports can bound RRULE before DTSTART. DTSTART still defines
		// the first iCalendar instance; do not send an inverted EAS range.
		until := *p.Until
		if until.Before(start) {
			until = start
		}
		field("Until", formatCalendarTime(&until))
	}
	if len(days) > 0 {
		mask := 0
		for _, d := range days {
			mask |= 1 << dayIndex(d)
		}
		field("DayOfWeek", strconv.Itoa(mask))
	}
	if p.Frequency == "WEEKLY" {
		field("FirstDayOfWeek", strconv.Itoa(dayIndex(p.WeekStart)))
	}
	if ordinal != 0 {
		if ordinal == -1 {
			ordinal = 5
		}
		field("WeekOfMonth", strconv.Itoa(ordinal))
	} else {
		day := p.Day
		if p.ClampDay > 0 {
			day = p.ClampDay
		}
		if day > 0 {
			field("DayOfMonth", strconv.Itoa(day))
		}
	}
	if p.Month > 0 {
		field("MonthOfYear", strconv.Itoa(p.Month))
	}
	b.WriteString(`</Calendar:Recurrence>`)
	exceptions, err := calutil.RecurrenceExceptions(data)
	if err != nil {
		return "", err
	}
	if len(exceptions) > 256 {
		return "", fmt.Errorf("too many EAS exceptions")
	}
	b.WriteString(`<Calendar:Exceptions xmlns:Calendar="Calendar:">`)
	version, _ := ctx.Value(easVersionKey{}).(string)
	for _, e := range exceptions {
		b.WriteString(`<Calendar:Exception>`)
		if version == "16.0" || version == "16.1" {
			fmt.Fprintf(&b, `<InstanceId xmlns="AirSyncBase:">%s</InstanceId>`, e.Original.UTC().Format(time.RFC3339))
		} else {
			field("ExceptionStartTime", formatCalendarTime(&e.Original))
		}
		if e.Cancelled {
			field("Deleted", "1")
		} else {
			field("Deleted", "0")
			field("Subject", e.Occurrence.Summary)
			field("StartTime", formatCalendarTime(e.Occurrence.Start))
			field("EndTime", formatCalendarTime(e.Occurrence.End))
			day := "0"
			if e.Occurrence.AllDay {
				day = "1"
			}
			field("AllDayEvent", day)
			wire, err := calutil.OccurrenceMessage(e.Occurrence, false)
			if err != nil {
				return "", err
			}
			if version == "16.0" || version == "16.1" {
				b.WriteString(calendarLocationXML(ctx, wire))
			} else {
				field("Location", e.Occurrence.Location)
			}
			b.WriteString(calendarExceptionMeetingXML(wire, viewer))
			b.WriteString(`<Body xmlns="AirSyncBase:"><Type>1</Type><Data>` + xmlEscape(e.Occurrence.Description) + `</Data></Body>`)
		}
		b.WriteString(`</Calendar:Exception>`)
	}
	b.WriteString(`</Calendar:Exceptions>`)
	return b.String(), nil
}

func legacyRecurrenceTextProperty(data, property string) string {
	for _, line := range unfoldICS(data) {
		if strings.EqualFold(strings.SplitN(strings.SplitN(line, ":", 2)[0], ";", 2)[0], property) {
			return strings.NewReplacer(`\n`, "\n", `\N`, "\n", `\,`, ",", `\;`, ";", `\\`, `\`).Replace(icsValue(line))
		}
	}
	return ""
}

func legacyRecurrenceMeetingXML(data, viewer string, p calutil.ParseResult) string {
	var out strings.Builder
	field := func(k, v string) {
		fmt.Fprintf(&out, `<Calendar:%s xmlns:Calendar="Calendar:">%s</Calendar:%s>`, k, xmlEscape(v), k)
	}
	busy := "2"
	if strings.EqualFold(p.Status, "CANCELLED") || strings.EqualFold(legacyRecurrenceTextProperty(data, "TRANSP"), "TRANSPARENT") {
		busy = "0"
	} else {
		switch strings.ToUpper(legacyRecurrenceTextProperty(data, "X-MICROSOFT-CDO-BUSYSTATUS")) {
		case "TENTATIVE":
			busy = "1"
		case "OOF":
			busy = "3"
		case "WORKINGELSEWHERE":
			busy = "4"
		}
	}
	if stamp := legacyRecurrenceTextProperty(data, "DTSTAMP"); stamp != "" {
		field("DTStamp", stamp)
	}
	field("BusyStatus", busy)
	status := 0
	if len(p.Attendees) > 0 {
		status = 1
		if !strings.EqualFold(p.Organizer.Email, viewer) {
			status |= 2
		}
	}
	if p.Status == "CANCELLED" {
		status |= 4
	}
	field("MeetingStatus", fmt.Sprint(status))
	response := "0"
	if len(p.Attendees) > 0 {
		response = "5"
		if strings.EqualFold(p.Organizer.Email, viewer) {
			response = "1"
		} else {
			for _, a := range p.Attendees {
				if strings.EqualFold(a.Email, viewer) {
					response = fieldOr(map[string]string{"ACCEPTED": "3", "TENTATIVE": "2", "DECLINED": "4"}[strings.ToUpper(a.PartStat)], "5")
				}
			}
		}
	}
	field("ResponseType", response)
	if p.Organizer.Email != "" {
		field("OrganizerEmail", p.Organizer.Email)
		field("OrganizerName", fieldOr(p.Organizer.Name, p.Organizer.Email))
	}
	if len(p.Attendees) > 0 {
		out.WriteString(`<Calendar:Attendees xmlns:Calendar="Calendar:">`)
		for _, a := range p.Attendees {
			out.WriteString(`<Calendar:Attendee>`)
			field("Email", a.Email)
			field("Name", fieldOr(a.Name, a.Email))
			typ := "1"
			if a.Role == "OPT-PARTICIPANT" {
				typ = "2"
			}
			if a.CUType == "RESOURCE" || a.CUType == "ROOM" {
				typ = "3"
			}
			field("AttendeeType", typ)
			state := map[string]string{"ACCEPTED": "3", "TENTATIVE": "2", "DECLINED": "4"}[a.PartStat]
			if state == "" {
				state = "5"
			}
			field("AttendeeStatus", state)
			out.WriteString(`</Calendar:Attendee>`)
		}
		out.WriteString(`</Calendar:Attendees>`)
	}
	return out.String()
}

func recurrenceProjectionFixtures(t testing.TB) []string {
	t.Helper()
	base := recurrenceData("20260301T090000Z", "FREQ=DAILY;COUNT=8")
	cases := []string{base, strings.Replace(base, "RRULE:FREQ=DAILY;COUNT=8\r\n", "", 1), "malformed", strings.Replace(base, "DTSTART:20260301T090000Z\r\n", "", 1), strings.Replace(base, "UID:recurrence-test\r\n", "", 1)}
	for _, rule := range []string{"FREQ=WEEKLY;BYDAY=SU,TU;WKST=SU;COUNT=8", "FREQ=MONTHLY;BYDAY=MO;BYSETPOS=-1;COUNT=8", "FREQ=YEARLY;BYMONTH=3;BYMONTHDAY=1;COUNT=8", "FREQ=DAILY;UNTIL=20250201T090000Z", "FREQ=DAILY;COUNT=1000", "FREQ=HOURLY;COUNT=8", "FREQ=DAILY;COUNT=0", "FREQ=DAILY;BYSECOND=3", "FREQ=DAILY;COUNT=8;UNTIL=20261201T090000Z"} {
		cases = append(cases, recurrenceData("20260301T090000Z", rule))
	}
	for _, zone := range []string{"America/New_York", "Europe/Berlin", "Asia/Kolkata", "Australia/Lord_Howe"} {
		v, e := calutil.SetClientTimezone(base, zone)
		if e != nil {
			t.Fatal(e)
		}
		cases = append(cases, v)
	}
	allDay := strings.ReplaceAll(strings.ReplaceAll(base, "DTSTART:20260301T090000Z", "DTSTART;VALUE=DATE:20260301"), "DTEND:20260301T100000Z", "DTEND;VALUE=DATE:20260302")
	cases = append(cases, allDay)
	for _, data := range []string{base, allDay} {
		id, e := calutil.RecurrenceIDAtIndex(data, 2)
		if e != nil {
			t.Fatal(e)
		}
		cancelled, _, _, e := calutil.ChangeOccurrence(data, id, calutil.OccurrenceChange{Cancel: true})
		if e != nil {
			t.Fatal(e)
		}
		cases = append(cases, cancelled)
		summary := "Edited Ж & plan"
		changed, _, _, e := calutil.ChangeOccurrence(data, id, calutil.OccurrenceChange{Summary: &summary})
		if e != nil {
			t.Fatal(e)
		}
		cases = append(cases, changed)
	}
	detached := "BEGIN:VEVENT\r\nUID:recurrence-test\r\nRECURRENCE-ID:20260302T090000Z\r\nDTSTART:20260302T110000Z\r\nDTEND:20260302T120000Z\r\nSUMMARY:Moved\r\nEND:VEVENT\r\n"
	for _, part := range []string{detached, detached + detached, strings.Replace(detached, "UID:recurrence-test", "UID:foreign", 1), strings.Replace(detached, "RECURRENCE-ID:", "RECURRENCE-ID;RANGE=THISANDFUTURE:", 1), strings.Replace(detached, "RECURRENCE-ID:20260302T090000Z", "RECURRENCE-ID;VALUE=DATE:20260302", 1)} {
		cases = append(cases, strings.Replace(base, "END:VCALENDAR", part+"END:VCALENDAR", 1))
	}
	cases = append(cases, strings.Replace(base, "RRULE:", "RDATE:20260310T090000Z\r\nRRULE:", 1), strings.Replace(base, "END:VEVENT", "TRANSP:TRANSPARENT\r\nX-MICROSOFT-CDO-BUSYSTATUS:OOF\r\nEND:VEVENT", 1))
	return cases
}

func TestDecodedRecurrenceProjectionMatchesPrevious(t *testing.T) {
	for i, data := range recurrenceProjectionFixtures(t) {
		for _, version := range []string{"12.1", "14.1", "16.0", "16.1"} {
			t.Run(fmt.Sprintf("%d/%s", i, version), func(t *testing.T) {
				ctx := context.WithValue(context.Background(), easVersionKey{}, version)
				want, old := legacyRecurrenceXML(ctx, data, "guest@example.test")
				got, current := calendarRecurrenceXML(ctx, data, "guest@example.test")
				if (old == nil) != (current == nil) || got != want {
					t.Fatalf("wire/error changed: %v / %v", old, current)
				}
				cal, p, err := calutil.DecodeICS(data)
				// Meeting fields must use the pre-normalization result and original text.
				meeting := calendarMeetingParsedXML(data, "guest@example.test", p)
				if oldMeeting := legacyRecurrenceMeetingXML(data, "guest@example.test", p); meeting != oldMeeting {
					t.Fatal("meeting text changed")
				}
				for n := 0; n < 3; n++ {
					got, current = calendarDecodedRecurrenceXML(ctx, cal, err, "guest@example.test")
					if (old == nil) != (current == nil) || got != want {
						t.Fatalf("reused wire/error changed: %v / %v", old, current)
					}
				}
			})
		}
	}
}

func TestCalendarTextPropertyReaderMatchesPrevious(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	cases := []string{"DTSTAMP:\r\nDTSTAMP:second", "DTSTAMP;X=one: value\\nnext\\,comma\\;semi\\\\slash\r\n", ";:empty\nDTSTAMP;X=\"a:b\":last", "BEGIN:VALARM\nTRANSP:TRANSPARENT\nEND:VALARM\nTRANSP:OPAQUE", "DTSTAMP:value\r\n continued\r\n\tmore", "DTSTAMP\r\n"}
	for i := 0; i < 200; i++ {
		var b strings.Builder
		for n := 0; n < 12; n++ {
			names := []string{"DTSTAMP", "dtstamp", "TRANSP", "X-MICROSOFT-CDO-BUSYSTATUS", "OTHER", " UID"}
			b.WriteString(names[r.Intn(len(names))])
			b.WriteString([]string{":", ";X=one:", ";X=\"a:b\":", ""}[r.Intn(4)])
			for k := 0; k < 16; k++ {
				chars := []rune("abc Ж&\\nN,;:\r\t")
				b.WriteRune(chars[r.Intn(len(chars))])
			}
			b.WriteString("\r\n")
		}
		cases = append(cases, b.String())
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, raw := range cases {
				lines := unfoldICS(raw)
				for _, name := range []string{"DTSTAMP", "TRANSP", "X-MICROSOFT-CDO-BUSYSTATUS", "OTHER", ""} {
					want := legacyRecurrenceTextProperty(raw, name)
					if got := davTextPropertyLines(lines, name); got != want {
						t.Errorf("property %q changed: %q / %q", name, got, want)
					}
				}
			}
		}()
	}
	wg.Wait()
}

func (h *easHandler) legacyRecurrenceVisitCalendarObjects(ctx context.Context, u *storage.User, objs []*storage.CalendarObject, visit func(calendarAdd) error) error {
	cutoff := filterCutoff(contextPreferences(ctx).Filter, time.Now().UTC())
	// Bound prefetched file metadata while retaining the same time cutoff.
	for start := 0; start < len(objs); start += 500 {
		if err := h.legacyRecurrenceVisitCalendarObjectBatch(ctx, u, objs[start:min(start+500, len(objs))], cutoff, visit); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (h *easHandler) legacyRecurrenceVisitCalendarObjectBatch(ctx context.Context, u *storage.User, objs []*storage.CalendarObject, cutoff time.Time, visit func(calendarAdd) error) error {
	version, _ := ctx.Value(easVersionKey{}).(string)
	includeFiles := version == "16.0" || version == "16.1"
	var batches map[string]storage.CalendarAttachmentBatch
	if reader, ok := h.store.(storage.CalendarAttachmentBatchReader); ok {
		ids := make([]string, len(objs))
		for i, o := range objs {
			ids[i] = o.ID
		}
		var err error
		batches, err = reader.ReadCalendarAttachmentBatch(ctx, u.ID, ids, includeFiles)
		if err != nil {
			return err
		}
	}
	for _, o := range objs {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Retain the RSVP record for safe retries/reacceptance, but expose a
		// deletion to ActiveSync as required for a declined meeting.
		parsed, _ := calutil.ParseICS(o.Data)
		if parsed.DeclinedBy(u.Email) && !isRecurringCalendar(o.Data) {
			continue
		}
		if !cutoff.IsZero() && o.DTEnd != nil && o.DTEnd.Before(cutoff) && !strings.Contains(strings.ToUpper(o.Data), "RRULE:") {
			continue
		}
		ev := parsedICalEvent(parsed)
		start, end := formatASTime(o.DTStart), formatASTime(o.DTEnd)
		if start == "" {
			start = ev.Start
		}
		if end == "" {
			end = ev.End
		}
		subject := ev.Summary
		if subject == "" {
			subject = o.UID
		}
		var links []storage.CalendarAttachmentLink
		var attachments string
		batch, found := batches[o.ID]
		if batches != nil && !found {
			return storage.ErrNotFound
		}
		if batches != nil && !batch.Individual {
			if includeFiles {
				attachments = renderCalendarAttachmentsXML(o.ID, batch.Files, nil)
			}
		} else {
			var err error
			links, err = h.store.CalendarAttachmentLinks(ctx, o.ID, u.ID)
			if err != nil {
				return err
			}
			attachments, err = h.calendarAttachmentsXML(ctx, o.ID, links...)
			if err != nil {
				return err
			}
		}
		locationXML := ""
		if includeFiles {
			locationXML = calendarLocationParsedXML(parsed)
		}
		recurrence, err := legacyRecurrenceXML(ctx, o.Data, u.Email)
		if err != nil {
			return err
		}
		if err := visit(calendarAdd{
			ServerID:       o.ID, // calendar object UUID
			Subject:        subject,
			Location:       ev.Location,
			LocationXML:    locationXML,
			StartTime:      start,
			EndTime:        end,
			UID:            o.UID,
			AllDay:         ev.AllDay,
			MeetingXML:     legacyRecurrenceMeetingXML(o.Data, u.Email, parsed) + recurrence,
			AttachmentsXML: attachments,
			Body:           calendarDownloadDescription(ev.Description, links),
		}); err != nil {
			return err
		}
	}
	return nil
}

func TestDecodedCalendarVisitorMatchesPrevious(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx, h, u, id, _ := calendarSnapshotRecurrenceFixture(t, driver, 100, 1)
			objects, e := h.store.ListCalendarObjects(ctx, id)
			if e != nil {
				t.Fatal(e)
			}
			var adds []calendarAdd
			if e = h.legacyRecurrenceVisitCalendarObjects(ctx, u, objects, func(a calendarAdd) error { adds = append(adds, a); return nil }); e != nil {
				t.Fatal(e)
			}
			want := renderCalendarSyncXML("key", id, adds, nil)
			got, _, e := h.syncCalendar(ctx, u, id, "key", false, nil)
			if e != nil || got != want {
				t.Fatalf("projection changed: %v", e)
			}
		})
	}
}
