package flowsync

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/storage"
)

// Attachment metadata is stored separately from the VEVENT. Including it in
// the change key also wakes streaming subscribers when only a file changes.
func ewsCalendarChangeKey(o *storage.CalendarObject, files []*storage.CalendarAttachment) string {
	type fileVersion struct {
		ID, Name, ContentType string
		Size                  int64
	}
	versions := make([]fileVersion, 0, len(files))
	for _, f := range files {
		versions = append(versions, fileVersion{f.ID, f.Filename, f.ContentType, f.Size})
	}
	data, _ := json.Marshal(versions)
	return digest(o.ETag + ":" + string(data))
}

func ewsParticipantResponse(partStat string) string {
	switch strings.ToUpper(partStat) {
	case "ACCEPTED":
		return "Accept"
	case "DECLINED":
		return "Decline"
	case "TENTATIVE":
		return "Tentative"
	case "", "NEEDS-ACTION":
		return "NoResponseReceived"
	default:
		return "Unknown"
	}
}

func ewsCalendarMailbox(a calutil.Attendee) string {
	return fmt.Sprintf(`<t:Mailbox><t:Name>%s</t:Name><t:EmailAddress>%s</t:EmailAddress><t:RoutingType>SMTP</t:RoutingType></t:Mailbox>`, xmlEscape(a.Name), xmlEscape(a.Email))
}

// Used by GetItem, FindItem and consequently the durable SyncFolderItems diff.
// Serialize the same meeting data on all paths, with EWS ItemType fields first.
func (h *ewsHandler) calendarItemXML(ctx context.Context, u *storage.User, o *storage.CalendarObject, includeBody bool) (string, error) {
	files, err := h.store.ListCalendarEventAttachments(ctx, o.ID)
	if err != nil {
		return "", err
	}
	ev, err := calutil.ParseICS(o.Data)
	if err != nil {
		return "", err
	}
	subject := ev.Summary
	if subject == "" {
		subject = o.UID
	}
	metadata, err := calendarMetadataXML(o.Data)
	if err != nil {
		return "", err
	}
	start, end := ev.Start, ev.End
	if start == nil {
		start = o.DTStart
	}
	if end == nil {
		end = o.DTEnd
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<t:CalendarItem><t:ItemId Id="%s" ChangeKey="%s"/><t:ParentFolderId Id="%s"/><t:ItemClass>IPM.Appointment</t:ItemClass><t:Subject>%s</t:Subject>`, xmlEscape(o.ID), xmlEscape(ewsCalendarChangeKey(o, files)), xmlEscape(o.CalendarID), xmlEscape(subject))
	canModify := h.calendarObjectWrite(ctx, u.ID, o) == nil
	if includeBody {
		cal, err := h.ewsCalendarObject(ctx, u.ID, o, false)
		if err != nil {
			return "", err
		}
		links, err := h.store.CalendarAttachmentLinks(ctx, o.ID, cal.UserID)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, `<t:Body BodyType="Text">%s</t:Body>`, xmlEscape(calendarDownloadDescription(ev.Description, links)))
	}
	// Empty collections explicitly clear cached participants/files after removal.
	b.WriteString(`<t:Attachments>`)
	for _, f := range files {
		fmt.Fprintf(&b, `<t:%s><t:AttachmentId Id="%s"/><t:Name>%s</t:Name><t:ContentType>%s</t:ContentType><t:Size>%d</t:Size><t:IsInline>false</t:IsInline></t:%s>`, ewsCalendarAttachmentTag(f.EWSItemType, f.EWSItemXML), xmlEscape("calendar:"+o.ID+":"+f.ID), xmlEscape(f.Filename), xmlEscape(f.ContentType), f.Size, ewsCalendarAttachmentTag(f.EWSItemType, f.EWSItemXML))
	}
	fmt.Fprintf(&b, `</t:Attachments><t:HasAttachments>%t</t:HasAttachments>`, len(files) > 0)
	b.WriteString(metadata)
	fmt.Fprintf(&b, `<t:EffectiveRights><t:CreateAssociated>false</t:CreateAssociated><t:CreateContents>false</t:CreateContents><t:CreateHierarchy>false</t:CreateHierarchy><t:Delete>%t</t:Delete><t:Modify>%t</t:Modify><t:Read>true</t:Read></t:EffectiveRights>`, canModify, canModify)

	fmt.Fprintf(&b, `<t:UID>%s</t:UID><t:Start>%s</t:Start><t:End>%s</t:End><t:IsAllDayEvent>%t</t:IsAllDayEvent>`, xmlEscape(o.UID), ewsDate(start), ewsDate(end), ev.AllDay)
	busy := "Busy"
	if strings.EqualFold(davTextProperty(o.Data, "TRANSP"), "TRANSPARENT") || strings.EqualFold(ev.Status, "CANCELLED") {
		busy = "Free"
	} else if strings.EqualFold(ev.Status, "TENTATIVE") {
		busy = "Tentative"
	}
	if busy != "Free" {
		switch strings.ToUpper(davTextProperty(o.Data, "X-MICROSOFT-CDO-BUSYSTATUS")) {
		case "OOF":
			busy = "OOF"
		case "WORKINGELSEWHERE":
			busy = "WorkingElsewhere"
		case "NODATA":
			busy = "NoData"
		case "TENTATIVE":
			busy = "Tentative"
		}
	}
	fmt.Fprintf(&b, `<t:LegacyFreeBusyStatus>%s</t:LegacyFreeBusyStatus><t:Location>%s</t:Location><t:IsMeeting>%t</t:IsMeeting><t:IsCancelled>%t</t:IsCancelled>`, busy, xmlEscape(ev.Location), len(ev.Attendees) > 0, strings.EqualFold(ev.Status, "CANCELLED"))
	if !isRecurringCalendar(o.Data) {
		b.WriteString(`<t:CalendarItemType>Single</t:CalendarItemType>`)
	}

	if isRecurringCalendar(o.Data) {
		recurrence, err := ewsRecurrenceXML(o.Data)
		if err != nil {
			if raw, _ := ctx.Value(rawCalendarContextKey{}).(bool); !raw {
				return "", fmt.Errorf("%w: %v", errExchangeRecurrence, err)
			}
			recurrence = ""
		}
		b.WriteString("<t:CalendarItemType>RecurringMaster</t:CalendarItemType>" + recurrence)
		exceptions, err := calutil.RecurrenceExceptions(o.Data)
		if err != nil {
			return "", err
		}
		b.WriteString("<t:ModifiedOccurrences>")
		for _, e := range exceptions {
			if !e.Cancelled {
				fmt.Fprintf(&b, `<t:Occurrence><t:ItemId Id="%s" ChangeKey="%s"/><t:Start>%s</t:Start><t:End>%s</t:End><t:OriginalStart>%s</t:OriginalStart></t:Occurrence>`, xmlEscape(occurrenceItemID(o.ID, e.ID)), xmlEscape(ewsCalendarChangeKey(o, files)), ewsDate(e.Occurrence.Start), ewsDate(e.Occurrence.End), ewsDate(&e.Original))
			}
		}
		b.WriteString("</t:ModifiedOccurrences><t:DeletedOccurrences>")
		for _, e := range exceptions {
			if e.Cancelled {
				fmt.Fprintf(&b, `<t:DeletedOccurrence><t:Start>%s</t:Start></t:DeletedOccurrence>`, ewsDate(&e.Original))
			}
		}
		b.WriteString("</t:DeletedOccurrences>")
	}
	zone := calutil.ReadRecurrence(o.Data).Timezone
	if zone == "" || zone == "floating" {
		zone = "UTC"
	}
	if windows := ianaWindowsZones[zone]; windows != "" {
		zone = windows
	}
	// Mac Outlook unconditionally decodes both Id and Name; missing Name
	// crashes its CTimeZoneDefinition constructor while parsing the response.
	fmt.Fprintf(&b, `<t:StartTimeZone Id="%s" Name="%s"/><t:EndTimeZone Id="%s" Name="%s"/>`, xmlEscape(zone), xmlEscape(zone), xmlEscape(zone), xmlEscape(zone))
	response := "Unknown"
	for _, a := range ev.Attendees {
		if strings.EqualFold(a.Email, u.Email) {
			response = ewsParticipantResponse(a.PartStat)
		}
	}
	if ev.Organizer.Email != "" && strings.EqualFold(ev.Organizer.Email, u.Email) {
		response = "Organizer"
	}
	fmt.Fprintf(&b, `<t:MyResponseType>%s</t:MyResponseType>`, response)
	if ev.Organizer.Email != "" {
		b.WriteString(`<t:Organizer>` + ewsCalendarMailbox(ev.Organizer) + `</t:Organizer>`)
	}
	groups := map[string][]calutil.Attendee{}
	for _, a := range ev.Attendees {
		group := "RequiredAttendees"
		if strings.EqualFold(a.CUType, "ROOM") || strings.EqualFold(a.CUType, "RESOURCE") {
			group = "Resources"
		} else if strings.EqualFold(a.Role, "OPT-PARTICIPANT") {
			group = "OptionalAttendees"
		}
		groups[group] = append(groups[group], a)
	}
	for _, group := range []string{"RequiredAttendees", "OptionalAttendees", "Resources"} {
		fmt.Fprintf(&b, `<t:%s>`, group)
		for _, a := range groups[group] {
			fmt.Fprintf(&b, `<t:Attendee>%s<t:ResponseType>%s</t:ResponseType></t:Attendee>`, ewsCalendarMailbox(a), ewsParticipantResponse(a.PartStat))
		}
		fmt.Fprintf(&b, `</t:%s>`, group)
	}
	state := 0
	if len(ev.Attendees) > 0 {
		state |= 1
		if response != "Organizer" {
			state |= 2
		}
	}
	if strings.EqualFold(ev.Status, "CANCELLED") {
		state |= 4
	}
	fmt.Fprintf(&b, `<t:AppointmentSequenceNumber>%d</t:AppointmentSequenceNumber><t:AppointmentState>%d</t:AppointmentState><t:IsOrganizer>%t</t:IsOrganizer></t:CalendarItem>`, ev.Sequence, state, response == "Organizer")
	return b.String(), nil
}
