// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-ical"
	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/storage"
)

// Calendar edits use the same atomic scheduling/outbox path as CalDAV. In
// particular an attendee-only edit must not be acknowledged and discarded.
func (h *easHandler) wbCalendar(ctx context.Context, u *storage.User, calendarID string, op clientOp) (string, error) {
	var obj *storage.CalendarObject
	clientUID := op.Fields["ClientUid"]
	if n := op.ApplicationData.child("ClientUid"); n != nil {
		clientUID = n.Text
	}
	if utf8.RuneCountInString(clientUID) > 300 || strings.ContainsAny(clientUID, "\r\n\x00") {
		return op.ServerID, fmt.Errorf("invalid calendar client UID")
	}
	if op.Kind == "add" {
		uid := op.Fields["UID"]
		device, _ := ctx.Value(taskDeviceKey{}).(string)
		href := storage.NewID() + ".ics"
		if device != "" && op.ClientID != "" {
			href = "eas-" + digest(device+"\x00"+op.ClientID) + ".ics"
			old, err := h.store.GetCalendarObject(ctx, calendarID, href)
			if err == nil {
				if uid != "" && old.UID != uid {
					return "", storage.ErrCalendarConflict
				}
				return old.ID, nil // retry after an accepted Add, including a restart
			}
			if err != storage.ErrNotFound {
				return "", err
			}
		}
		if clientUID != "" {
			// After MoveItems the same event may be retried as Add. Its href
			// can predate EAS (web/ticket import), so also match its actual UID
			// within this collection. Never collapse similar titles or times.
			if old, err := h.store.GetCalendarObjectByUID(ctx, calendarID, clientUID); err == nil {
				return old.ID, nil
			} else if !errors.Is(err, storage.ErrNotFound) {
				return "", err
			}
			// ClientId identifies a request; ClientUid identifies the event
			// across retries with a new ClientId/device (MS-ASCAL 2.2.2.13).
			// Scope to the authenticated user and collection. Never compare
			// titles/times or overwrite a newer edit when replaying an Add.
			href = "eas-clientuid-" + digest(u.ID+"\x00"+clientUID) + ".ics"
			old, err := h.store.GetCalendarObject(ctx, calendarID, href)
			if err == nil {
				return old.ID, nil
			}
			if !errors.Is(err, storage.ErrNotFound) {
				return "", err
			}
		}
		if uid == "" {
			uid = storage.NewID()
		}
		obj = &storage.CalendarObject{CalendarID: calendarID, UID: uid, HrefName: href, Component: "VEVENT", CreateOnly: true}
		obj.Data = buildVEVENT(uid, "", "", nil, nil, false)
	} else {
		var err error
		obj, err = h.store.GetCalendarObjectByID(ctx, op.ServerID)
		if err != nil {
			return op.ServerID, err
		}
		if obj.CalendarID != calendarID {
			return op.ServerID, storage.ErrUnauthorized
		}
		obj.ExpectedETag = obj.ETag
	}

	if op.InstanceID != "" {
		version, _ := ctx.Value(easVersionKey{}).(string)
		if version != "16.0" && version != "16.1" {
			return op.ServerID, fmt.Errorf("InstanceId requires EAS 16.x")
		}
		if op.Kind != "change" && op.Kind != "delete" {
			return op.ServerID, fmt.Errorf("invalid instance operation")
		}
		rid, err := easInstanceRID(obj.Data, op.InstanceID)
		if err != nil {
			return op.ServerID, err
		}
		current, err := calutil.GetOccurrence(obj.Data, rid)
		if err != nil {
			return op.ServerID, err
		}
		change := calutil.OccurrenceChange{Cancel: op.Kind == "delete"}
		if !change.Cancel {
			if op.ApplicationData.child("Recurrence") != nil || op.ApplicationData.child("Exceptions") != nil {
				return op.ServerID, fmt.Errorf("instance cannot change recurrence")
			}
			wire, err := calutil.OccurrenceMessage(current, false)
			if err != nil {
				return op.ServerID, err
			}
			edited, err := editEASCalendar(wire, u, op)
			if err != nil {
				return op.ServerID, err
			}
			after, err := calutil.ParseICS(edited)
			if err != nil {
				return op.ServerID, err
			}
			if err = validateEASInstanceEdit(wire, edited, op.ApplicationData); err != nil {
				return op.ServerID, err
			}
			change = occurrenceDelta(current.ParseResult, after)
			if !change.ResetResponses {
				return obj.ID, nil
			}
		}
		saved, err := h.store.ChangeCalendarOccurrence(ctx, u.ID, obj.ID, obj.ETag, rid, change)
		if err != nil {
			return op.ServerID, err
		}
		return saved.ID, nil
	}
	if op.Kind == "delete" {
		return obj.ID, h.store.DeleteCalendarMeeting(ctx, u.ID, obj)
	}
	if op.Kind != "add" && op.Kind != "change" {
		return op.ServerID, fmt.Errorf("invalid calendar operation")
	}
	data, err := editEASCalendar(obj.Data, u, op)
	if err != nil {
		return op.ServerID, err
	}

	version, _ := ctx.Value(easVersionKey{}).(string)
	exceptions := op.ApplicationData.child("Exceptions")
	if exceptions != nil && (version == "16.0" || version == "16.1") {
		return op.ServerID, fmt.Errorf("EAS 16.x exceptions require InstanceId")
	}
	data, err = finishEASRecurrence(data, obj.Data, op)
	if err != nil {
		return op.ServerID, err
	}
	edits, candidate, err := easExceptionEdits(data, u, exceptions)
	if err != nil {
		return op.ServerID, err
	}
	if op.Kind == "change" && calutil.CalendarMasterEqual(obj.Data, data) && len(edits) > 0 {
		saved, err := h.store.ChangeCalendarOccurrences(ctx, u.ID, obj.ID, obj.ETag, edits)
		if err != nil {
			return op.ServerID, err
		}
		return saved.ID, nil
	}
	data = candidate
	p, err := calutil.ParseICS(data)
	if err != nil || p.Start == nil || p.End == nil || !p.End.After(*p.Start) {
		return op.ServerID, fmt.Errorf("invalid calendar dates")
	}
	obj.Data, obj.DTStart, obj.DTEnd = data, p.Start, p.End
	saved, err := h.store.SaveCalendarClientObject(ctx, u.ID, obj)
	if err != nil {
		// The unique href and CreateOnly constraint arbitrate simultaneous
		// retries from different devices; return the winner's identity.
		if op.Kind == "add" && clientUID != "" && errors.Is(err, storage.ErrCalendarConflict) {
			if old, lookupErr := h.store.GetCalendarObject(ctx, calendarID, obj.HrefName); lookupErr == nil {
				return old.ID, nil
			}
		}
		return op.ServerID, err
	}
	return saved.ID, nil
}

func calendarEmail(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	a, err := mail.ParseAddress(raw)
	if err != nil || !strings.EqualFold(a.Address, raw) || strings.ContainsAny(raw, "\r\n") {
		return "", fmt.Errorf("invalid calendar email")
	}
	return strings.ToLower(a.Address), nil
}

// The iCalendar encoder escapes LF in text properties but rejects raw CR.
var easCalendarLineEndings = strings.NewReplacer("\r\n", "\n", "\r", "\n")

func editEASCalendar(data string, u *storage.User, op clientOp) (string, error) {
	cal, err := ical.NewDecoder(strings.NewReader(data)).Decode()
	if err != nil {
		return "", err
	}
	ev := calutil.MasterEvent(cal)
	if ev == nil {
		return "", fmt.Errorf("missing event")
	}
	if cal.Props.Get("PRODID") == nil {
		cal.Props.SetText("PRODID", calutil.ProdID)
	}
	if cal.Props.Get("VERSION") == nil {
		cal.Props.SetText("VERSION", "2.0")
	}
	if ev.Props.Get("DTSTAMP") == nil {
		ev.Props.SetDateTime("DTSTAMP", time.Now().UTC())
	}
	fields := make(map[string]string, len(op.Fields))
	if op.ApplicationData == nil {
		for k, v := range op.Fields {
			fields[k] = v
		}
	}
	// Direct children preserve empty values and avoid mistaking an attendee's
	// nested fields for event fields.
	if op.ApplicationData != nil {
		for _, n := range op.ApplicationData.Children {
			if len(n.Children) == 0 {
				fields[n.Name.Local] = n.Text
			}
		}
	}

	if body := op.ApplicationData.child("Body"); body != nil {
		description := body.Text
		if body.Name.Space == "AirSyncBase:" {
			if typ := body.value("Type"); typ != "" && typ != "1" {
				return "", fmt.Errorf("unsupported calendar body type")
			}
			description = body.value("Data")
		}
		ev.Props.SetText("DESCRIPTION", easCalendarLineEndings.Replace(description))
	}
	if err := editEASLocation(ev, op.ApplicationData, fields); err != nil {
		return "", err
	}
	storedUID, _ := ev.Props.Text("UID")
	if uid, ok := fields["UID"]; ok && uid != storedUID {
		return "", storage.ErrCalendarConflict
	}
	for field, prop := range map[string]string{"Subject": "SUMMARY", "Location": "LOCATION"} {
		if v, ok := fields[field]; ok {
			ev.Props.SetText(prop, easCalendarLineEndings.Replace(v))
		}
	}
	parsed, err := calutil.ParseICS(data)
	if err != nil && op.Kind != "add" {
		return "", err
	}
	allDay := parsed.AllDay
	if v, ok := fields["AllDayEvent"]; ok {
		if v != "0" && v != "1" {
			return "", fmt.Errorf("invalid all-day flag")
		}
		allDay = v == "1"
	}
	for field, prop := range map[string]string{"StartTime": "DTSTART", "EndTime": "DTEND"} {
		raw, changed := fields[field]
		_, dayChanged := fields["AllDayEvent"]
		if !changed && (!dayChanged || allDay == parsed.AllDay) {
			continue
		}
		t := parseASTime(raw)
		if !changed {
			if field == "StartTime" {
				t = parsed.Start
			} else {
				t = parsed.End
			}
		}
		if t == nil {
			return "", fmt.Errorf("invalid calendar time")
		}
		if allDay {
			ev.Props.SetDate(prop, *t)
		} else {
			ev.Props.SetDateTime(prop, *t)
		}
	}
	if v, ok := fields["BusyStatus"]; ok {
		status := map[string]string{"0": "FREE", "1": "TENTATIVE", "2": "BUSY", "3": "OOF", "4": "WORKINGELSEWHERE"}[v]
		if status == "" {
			return "", fmt.Errorf("invalid busy status")
		}
		meeting, _ := parseProtocolXML([]byte("<Event>" + calendarMeetingXML(data, u.Email) + "</Event>"))
		if meeting.find("BusyStatus").Text != v {
			ev.Props.SetText("X-MICROSOFT-CDO-BUSYSTATUS", status)
			transp := "OPAQUE"
			if v == "0" {
				transp = "TRANSPARENT"
			}
			ev.Props.SetText("TRANSP", transp)
		}
	}
	attendees := op.ApplicationData.child("Attendees")
	organizer := parsed.Organizer.Email
	if raw, ok := fields["OrganizerEmail"]; ok && raw != "" {
		requested, e := calendarEmail(raw)
		if e != nil {
			return "", e
		}
		if organizer != "" && !strings.EqualFold(requested, organizer) || organizer == "" && op.Kind != "add" && !strings.EqualFold(requested, u.Email) {
			return "", storage.ErrUnauthorized
		}
		organizer = requested
	}
	if attendees != nil && len(attendees.Children) > 0 && organizer == "" {
		organizer = u.Email
	}
	if organizer != "" && parsed.Organizer.Email == "" {
		name := organizer
		if strings.EqualFold(organizer, u.Email) {
			name = u.DisplayName
		}
		for _, component := range cal.Children {
			if component.Name != "VEVENT" {
				continue
			}
			p := ical.NewProp("ORGANIZER")
			p.Value = "mailto:" + organizer
			p.Params.Set("CN", fieldOr(fields["OrganizerName"], name))
			component.Props.Set(p)
		}
	}
	if attendees != nil {
		if len(attendees.Children) > 1000 {
			return "", fmt.Errorf("too many attendees")
		}
		var list []ical.Prop
		seen := map[string]bool{}
		for _, n := range attendees.Children {
			if n.Name.Local != "Attendee" {
				return "", fmt.Errorf("invalid attendee")
			}
			email, e := calendarEmail(n.value("Email"))
			if e != nil {
				return "", e
			}
			if seen[email] {
				continue
			}
			seen[email] = true
			p := ical.NewProp("ATTENDEE")
			p.Value = "mailto:" + email
			p.Params.Set("CN", n.value("Name"))
			p.Params.Set("ROLE", "REQ-PARTICIPANT")
			switch n.value("AttendeeType") {
			case "", "1":
			case "2":
				p.Params.Set("ROLE", "OPT-PARTICIPANT")
			case "3":
				p.Params.Set("CUTYPE", "RESOURCE")
			default:
				return "", fmt.Errorf("invalid attendee type")
			}
			// Organizer edits cannot forge replies; retain existing participant
			// state until PrepareOrganizerWrite decides whether a new RSVP is due.
			p.Params.Set("PARTSTAT", "NEEDS-ACTION")
			p.Params.Set("RSVP", "TRUE")
			if op.Kind == "add" && organizer != "" && !strings.EqualFold(organizer, u.Email) {
				// Imported copies retain visible responses, but never schedule
				// for this external organizer (PrepareOrganizerWrite enforces it).
				switch n.value("AttendeeStatus") {
				case "", "0", "5":
				case "2":
					p.Params.Set("PARTSTAT", "TENTATIVE")
				case "3":
					p.Params.Set("PARTSTAT", "ACCEPTED")
				case "4":
					p.Params.Set("PARTSTAT", "DECLINED")
				default:
					return "", fmt.Errorf("invalid imported attendee status")
				}
			}
			for _, old := range ev.Props.Values("ATTENDEE") {
				if strings.EqualFold(strings.TrimPrefix(old.Value, "mailto:"), email) {
					if old.Params.Get("CN") == "" && (n.value("Name") == "" || n.value("Name") == email) {
						delete(p.Params, "CN")
					}

					for _, k := range []string{"PARTSTAT", "RSVP", "SCHEDULE-AGENT"} {
						if v := old.Params.Get(k); v != "" {
							p.Params.Set(k, v)
						}
					}
				}
			}
			list = append(list, *p)
		}
		// Received meetings may echo their attendee list, but cannot change
		// it or schedule mail on behalf of the organizer.
		if organizer != "" && !strings.EqualFold(organizer, u.Email) && op.Kind != "add" {
			if len(seen) != len(parsed.Attendees) {
				return "", storage.ErrUnauthorized
			}
			for _, a := range parsed.Attendees {
				if !seen[strings.ToLower(a.Email)] {
					return "", storage.ErrUnauthorized
				}
			}
		} else {
			ev.Props["ATTENDEE"] = list
		}
	}
	var out strings.Builder
	if err := ical.NewEncoder(&out).Encode(cal); err != nil {
		return "", err
	}
	return out.String(), nil
}

// MS-ASAIRS Location (16.x) is a replacement property. An omitted property
// preserves the old point; an empty location clears it. Do not confuse nested
// DisplayName/Latitude fields with properties of the calendar event itself.
func editEASLocation(ev *ical.Component, app *protocolNode, fields map[string]string) error {
	location := app.child("Location")
	if location != nil && location.Name.Space == "AirSyncBase:" {
		name := location.value("DisplayName")
		if name == "" {
			var address []string
			for _, key := range []string{"Street", "City", "State", "PostalCode", "Country"} {
				if value := location.value(key); value != "" {
					address = append(address, value)
				}
			}
			name = strings.Join(address, ", ")
		}
		fields["Location"] = name
		lat, lon := location.child("Latitude"), location.child("Longitude")
		geo := ""
		if lat != nil || lon != nil {
			if lat == nil || lon == nil {
				return fmt.Errorf("incomplete calendar coordinates")
			}
			a, e1 := strconv.ParseFloat(strings.TrimSpace(lat.Text), 64)
			b, e2 := strconv.ParseFloat(strings.TrimSpace(lon.Text), 64)
			if e1 != nil || e2 != nil || math.IsNaN(a) || math.IsNaN(b) || math.Abs(a) > 90 || math.Abs(b) > 180 {
				return fmt.Errorf("invalid calendar coordinates")
			}
			geo = strconv.FormatFloat(a, 'f', -1, 64) + ";" + strconv.FormatFloat(b, 'f', -1, 64)
		}
		delete(ev.Props, "GEO")
		delete(ev.Props, "X-APPLE-STRUCTURED-LOCATION")
		if geo != "" {
			ev.Props.Set(&ical.Prop{Name: "GEO", Value: geo})
		}
	} else if name, changed := fields["Location"]; changed {
		old, _ := ev.Props.Text("LOCATION")
		if easCalendarLineEndings.Replace(name) != old {
			delete(ev.Props, "GEO")
			delete(ev.Props, "X-APPLE-STRUCTURED-LOCATION")
		}
	}
	return nil
}

func calendarLocationXML(ctx context.Context, data string) string {
	version, _ := ctx.Value(easVersionKey{}).(string)
	if version != "16.0" && version != "16.1" {
		return ""
	}
	p, _ := calutil.ParseICS(data)
	return calendarLocationParsedXML(p)
}

func calendarLocationParsedXML(p calutil.ParseResult) string {
	var out strings.Builder
	out.WriteString(`<Location xmlns="AirSyncBase:"><DisplayName>` + xmlEscape(p.Location) + `</DisplayName>`)
	parts := strings.Split(p.Geo, ";")
	if len(parts) == 2 {
		lat, e1 := strconv.ParseFloat(parts[0], 64)
		lon, e2 := strconv.ParseFloat(parts[1], 64)
		if e1 == nil && e2 == nil && !math.IsNaN(lat) && !math.IsNaN(lon) && math.Abs(lat) <= 90 && math.Abs(lon) <= 180 {
			out.WriteString(`<Latitude>` + strconv.FormatFloat(lat, 'f', -1, 64) + `</Latitude><Longitude>` + strconv.FormatFloat(lon, 'f', -1, 64) + `</Longitude>`)
		}
	}
	out.WriteString(`</Location>`)
	return out.String()
}

func calendarMeetingXML(data, viewer string) string {
	p, err := calutil.ParseICS(data)
	if err != nil {
		return ""
	}
	return calendarMeetingParsedXML(data, viewer, p)
}

func calendarMeetingParsedXML(data, viewer string, p calutil.ParseResult) string {
	// Preserve the legacy first text-property match, including nested components
	// and empty values, but unfold the original lines only once for this event.
	lines := unfoldICS(data)
	property := func(name string) string { return davTextPropertyLines(lines, name) }
	var out strings.Builder
	field := func(k, v string) {
		fmt.Fprintf(&out, `<Calendar:%s xmlns:Calendar="Calendar:">%s</Calendar:%s>`, k, xmlEscape(v), k)
	}
	busy := "2"
	if strings.EqualFold(p.Status, "CANCELLED") || strings.EqualFold(property("TRANSP"), "TRANSPARENT") {
		busy = "0"
	} else {
		switch strings.ToUpper(property("X-MICROSOFT-CDO-BUSYSTATUS")) {
		case "TENTATIVE":
			busy = "1"
		case "OOF":
			busy = "3"
		case "WORKINGELSEWHERE":
			busy = "4"
		}
	}
	if stamp := property("DTSTAMP"); stamp != "" {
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
