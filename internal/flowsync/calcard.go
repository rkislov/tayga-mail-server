// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/emersion/go-vcard"
	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/storage"
)

const (
	folderTypeTasks    = 7
	folderTypeCalendar = 8
	folderTypeContacts = 9
	// folderTypeNotes is ActiveSync folder type for Notes (MS-ASCMD).
)

type collectionKind int

const (
	kindMail collectionKind = iota
	kindCalendar
	kindContacts
	kindNotes
	kindTasks
)

type calendarAdd struct {
	ServerID       string
	Subject        string
	Location       string
	LocationXML    string
	StartTime      string
	EndTime        string
	UID            string
	AllDay         bool
	MeetingXML     string
	AttachmentsXML string
	Body           string
}

type contactAdd struct {
	ServerID  string
	FileAs    string
	FirstName string
	LastName  string
	Email1    string
	Mobile    string
}

func (h *easHandler) resolveCollection(ctx context.Context, userID, collectionID string) (collectionKind, error) {
	if collectionID == systemFolderID(userID, "tasks") {
		return kindTasks, nil
	}
	if _, err := h.mailboxByID(ctx, userID, collectionID); err == nil {
		return kindMail, nil
	}
	if _, err := h.store.GetCalendarByID(ctx, userID, collectionID); err == nil {
		return kindCalendar, nil
	}
	if _, err := h.store.GetAddressBookByID(ctx, userID, collectionID); err == nil {
		return kindContacts, nil
	}
	if _, err := h.store.GetNoteFolderByID(ctx, userID, collectionID); err == nil {
		return kindNotes, nil
	}
	return 0, storage.ErrNotFound
}

func (h *easHandler) syncCollection(ctx context.Context, u *storage.User, dev *storage.FlowSyncDevice, reqBody []byte, wbxml bool) (string, []byte, error) {
	_ = h.store.EnsureDAVDefaults(ctx, u.ID)
	_ = h.store.EnsureNoteDefaults(ctx, u.ID)

	collectionID := extractCollectionID(reqBody)
	classHint := strings.ToLower(extractClass(reqBody))

	if collectionID == "" {
		switch {
		case classHint == "tasks":
			collectionID = systemFolderID(u.ID, "tasks")
		case classHint == "calendar":
			cal, err := h.store.GetCalendarByName(ctx, u.ID, "default")
			if err != nil {
				return "", nil, err
			}
			collectionID = cal.ID
		case classHint == "contacts":
			ab, err := h.store.GetAddressBookByName(ctx, u.ID, "default")
			if err != nil {
				return "", nil, err
			}
			collectionID = ab.ID
		case classHint == "notes":
			nf, err := h.store.EnsureNoteFolder(ctx, u.ID, "notes", "Notes")
			if err != nil {
				return "", nil, err
			}
			collectionID = nf.ID
		default:
			mb, err := h.store.GetMailbox(ctx, u.ID, "INBOX")
			if err != nil {
				return "", nil, err
			}
			collectionID = mb.ID
		}
	}

	kind, err := h.resolveCollection(ctx, u.ID, collectionID)
	if err != nil {
		return "", nil, err
	}

	ctx = context.WithValue(ctx, taskDeviceKey{}, dev.ID)
	wbResults := h.applyWritebacks(ctx, u, kind, collectionID, parseSyncClientOps(reqBody))

	key, err := h.store.GetFlowSyncSyncKey(ctx, dev.ID, collectionID)
	if err != nil {
		return "", nil, err
	}
	next := nextSyncKey(key)
	if err := h.store.SetFlowSyncSyncKey(ctx, dev.ID, collectionID, next); err != nil {
		return "", nil, err
	}

	switch kind {
	case kindTasks:
		return h.syncTasks(ctx, u, collectionID, next, wbxml, wbResults)
	case kindCalendar:
		return h.syncCalendar(ctx, u, collectionID, next, wbxml, wbResults)
	case kindContacts:
		return h.syncContacts(ctx, collectionID, next, wbxml, wbResults)
	case kindNotes:
		return h.syncNotes(ctx, u, collectionID, next, wbxml, wbResults)
	default:
		return h.syncMailCollection(ctx, u, collectionID, next, wbxml, wbResults)
	}
}

type mailSnapshotKey struct{}
type mailSelectionKey struct{}

func (h *easHandler) syncMailCollection(ctx context.Context, u *storage.User, collectionID, next string, wbxml bool, wb []writebackResult) (string, []byte, error) {
	mb, err := h.mailboxByID(ctx, u.ID, collectionID)
	if err != nil {
		return "", nil, err
	}
	msgs, err := h.store.ListMessages(ctx, mb.ID)
	if err != nil {
		return "", nil, err
	}
	adds := make([]syncAdd, 0, len(msgs))
	metadata, _ := ctx.Value(mailSnapshotKey{}).(bool)
	selection, _ := ctx.Value(mailSelectionKey{}).(map[string]bool)
	preferences := contextPreferences(ctx)
	cutoff := filterCutoff(preferences.Filter, time.Now().UTC())
	for _, m := range msgs {
		if !cutoff.IsZero() && m.InternalDate.Before(cutoff) {
			continue
		}
		if selection != nil && !selection[m.ID] {
			continue
		}
		hdr := msgHeaders{Subject: m.Subject, From: m.FromAddr}
		content := messageContent{}
		if h.ms != nil && !metadata {
			raw, e := h.ms.Read(m.FilePath)
			if e != nil {
				return "", nil, e
			}
			content, e = parseMessageContent(raw)
			if e != nil {
				return "", nil, e
			}
			hdr.Subject = content.Subject
			hdr.From = content.From
		}
		body, bt, estimated, truncated := preferredBody(content, preferences)
		if metadata {
			body = digest(fmt.Sprintf("conversation-v1:%s:%d:%s", m.FilePath, m.Size, m.Flags))
		}
		conversation := mailConversation{}
		if !metadata {
			conversation, err = (&ewsHandler{store: h.store, ms: h.ms}).mailConversation(ctx, u, m, content)
			if err != nil {
				return "", nil, err
			}
		}
		adds = append(adds, syncAdd{
			ConversationID: conversation.ID, ConversationIndex: conversation.Index,
			ServerID:       m.ID,
			MeetingXML:     easMeetingMail(ctx, content, u.Email),
			NativeBodyType: content.nativeBodyType(),
			Body:           body, BodyType: bt, EstimatedSize: estimated, Truncated: truncated, To: content.To, Attachments: content.Attachments,
			Subject: hdr.Subject,
			From:    hdr.From,
			Date:    m.InternalDate.UTC().Format("2006-01-02T15:04:05.000Z"),
			Read:    storage.HasFlag(m.Flags, `\Seen`),
		})
	}
	if wbxml {
		return "", encodeSyncWBXML(next, collectionID, "Email", adds), nil
	}
	return renderMailSyncXML(next, collectionID, adds, wb), nil, nil
}

func (h *easHandler) syncCalendar(ctx context.Context, u *storage.User, collectionID, next string, wbxml bool, wb []writebackResult) (string, []byte, error) {
	objects, err := h.store.ListCalendarObjects(ctx, collectionID)
	if err != nil {
		return "", nil, err
	}
	adds := make([]calendarAdd, 0, len(objects))
	if err := h.visitCalendarObjects(ctx, u, objects, func(a calendarAdd) error { adds = append(adds, a); return nil }); err != nil {
		return "", nil, err
	}
	if wbxml {
		binary, err := encodeWire(renderCalendarSyncXML(next, collectionID, adds, wb))
		return "", binary, err
	}
	return renderCalendarSyncXML(next, collectionID, adds, wb), nil, nil
}

// Both wire Sync and Ping use identical event projection and access checks.
// A visitor lets Ping hash one event at a time without retaining a full XML tree.
func (h *easHandler) visitCalendarObjects(ctx context.Context, u *storage.User, objs []*storage.CalendarObject, visit func(calendarAdd) error) error {
	cutoff := filterCutoff(contextPreferences(ctx).Filter, time.Now().UTC())
	// Bound prefetched file metadata while retaining the same time cutoff.
	for start := 0; start < len(objs); start += 500 {
		if err := h.visitCalendarObjectBatch(ctx, u, objs[start:min(start+500, len(objs))], cutoff, visit); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (h *easHandler) visitCalendarObjectBatch(ctx context.Context, u *storage.User, objs []*storage.CalendarObject, cutoff time.Time, visit func(calendarAdd) error) error {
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
		calendar, parsed, decodeErr := calutil.DecodeICS(o.Data)
		if parsed.DeclinedBy(u.Email) && !isRecurringCalendar(o.Data) {
			continue
		}
		if !cutoff.IsZero() && o.DTEnd != nil && o.DTEnd.Before(cutoff) && !strings.Contains(strings.ToUpper(o.Data), "RRULE:") {
			continue
		}
		if window, ok := ctx.Value(calendarPingWindowKey{}).(*calendarPingWindow); ok {
			window.event(o, contextPreferences(ctx))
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
		if window, ok := ctx.Value(calendarPingWindowKey{}).(*calendarPingWindow); ok {
			window.links(links)
		}
		locationXML := ""
		if includeFiles {
			locationXML = calendarLocationParsedXML(parsed)
		}
		recurrence, err := calendarDecodedRecurrenceXML(ctx, calendar, decodeErr, u.Email)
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
			MeetingXML:     calendarMeetingParsedXML(o.Data, u.Email, parsed) + recurrence,
			AttachmentsXML: attachments,
			Body:           calendarDownloadDescription(ev.Description, links),
		}); err != nil {
			return err
		}
	}
	return nil
}

func (h *easHandler) syncContacts(ctx context.Context, collectionID, next string, wbxml bool, wb []writebackResult) (string, []byte, error) {
	objs, err := h.store.ListAddressObjects(ctx, collectionID)
	if err != nil {
		return "", nil, err
	}
	adds := make([]contactAdd, 0, len(objs))
	for _, o := range objs {
		c := parseVCard(o.Data)
		fileAs := c.FN
		if fileAs == "" {
			fileAs = strings.TrimSpace(c.FirstName + " " + c.LastName)
		}
		if fileAs == "" {
			fileAs = o.UID
		}
		adds = append(adds, contactAdd{
			ServerID:  o.ID, // address object UUID
			FileAs:    fileAs,
			FirstName: c.FirstName,
			LastName:  c.LastName,
			Email1:    c.Email,
			Mobile:    c.Tel,
		})
	}
	if wbxml {
		return "", encodeContactsSyncWBXML(next, collectionID, adds), nil
	}
	return renderContactsSyncXML(next, collectionID, adds, wb), nil, nil
}

func renderMailSyncXML(syncKey, collectionID string, adds []syncAdd, wb []writebackResult) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>`)
	b.WriteString(`<Sync xmlns="AirSync:"><Collections><Collection>`)
	fmt.Fprintf(&b, `<Class>Email</Class><SyncKey>%s</SyncKey>`, xmlEscape(syncKey))
	fmt.Fprintf(&b, `<CollectionId>%s</CollectionId>`, xmlEscape(collectionID))
	b.WriteString(`<Status>1</Status>`)
	b.WriteString(renderWritebackResponses(wb))
	b.WriteString(`<Commands>`)
	for _, a := range adds {
		b.WriteString(`<Add>`)
		fmt.Fprintf(&b, `<ServerId>%s</ServerId>`, xmlEscape(a.ServerID))
		b.WriteString(`<ApplicationData>`)
		fmt.Fprintf(&b, `<Email:Subject xmlns:Email="Email:">%s</Email:Subject>`, xmlEscape(a.Subject))
		if a.From != "" {
			fmt.Fprintf(&b, `<Email:From xmlns:Email="Email:">%s</Email:From>`, xmlEscape(a.From))
		}
		fmt.Fprintf(&b, `<Email:DateReceived xmlns:Email="Email:">%s</Email:DateReceived>`, xmlEscape(a.Date))
		fmt.Fprintf(&b, `<Email:Read xmlns:Email="Email:">%d</Email:Read>`, bool01(a.Read))
		fmt.Fprintf(&b, `<Email:To xmlns:Email="Email:">%s</Email:To>`, xmlEscape(a.To))
		b.WriteString(a.MeetingXML)
		b.WriteString(renderMailConversation(a))
		b.WriteString(renderMailBody(a))
		b.WriteString(`</ApplicationData></Add>`)
	}
	b.WriteString(`</Commands></Collection></Collections></Sync>`)
	return b.String()
}

func renderMailBody(a syncAdd) string {
	var b strings.Builder
	// Keep MIME base64-encoded in the XML intermediate to preserve its CRLFs.
	// encodeWire restores the original MIME text as a WBXML inline string.
	if a.BodyType == "4" {
		a.Body = base64.StdEncoding.EncodeToString([]byte(a.Body))
	}
	fmt.Fprintf(&b, `<Body xmlns="AirSyncBase:"><Type>%s</Type><EstimatedDataSize>%d</EstimatedDataSize><Truncated>%d</Truncated><Data>%s</Data></Body>`, xmlEscape(a.BodyType), a.EstimatedSize, bool01(a.Truncated), xmlEscape(a.Body))
	if a.NativeBodyType != "" {
		fmt.Fprintf(&b, `<NativeBodyType xmlns="AirSyncBase:">%s</NativeBodyType>`, xmlEscape(a.NativeBodyType))
	}
	if len(a.Attachments) > 0 {
		b.WriteString(`<Attachments xmlns="AirSyncBase:">`)
		for index, attachment := range a.Attachments {
			fmt.Fprintf(&b, `<Attachment><DisplayName>%s</DisplayName><FileReference>%s:%d</FileReference><Method>1</Method><EstimatedDataSize>%d</EstimatedDataSize>`, xmlEscape(attachment.Name), xmlEscape(a.ServerID), index, len(attachment.Data))
			if attachment.ContentID != "" {
				fmt.Fprintf(&b, `<ContentId>%s</ContentId>`, xmlEscape(attachment.ContentID))
			}
			if attachment.ContentLocation != "" {
				fmt.Fprintf(&b, `<ContentLocation>%s</ContentLocation>`, xmlEscape(attachment.ContentLocation))
			}
			fmt.Fprintf(&b, `<IsInline>%d</IsInline></Attachment>`, bool01(attachment.Inline))
		}
		b.WriteString(`</Attachments>`)
	}
	return b.String()
}

func renderCalendarSyncXML(syncKey, collectionID string, adds []calendarAdd, wb []writebackResult) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>`)
	b.WriteString(`<Sync xmlns="AirSync:"><Collections><Collection>`)
	fmt.Fprintf(&b, `<Class>Calendar</Class><SyncKey>%s</SyncKey>`, xmlEscape(syncKey))
	fmt.Fprintf(&b, `<CollectionId>%s</CollectionId>`, xmlEscape(collectionID))
	b.WriteString(`<Status>1</Status>`)
	b.WriteString(renderWritebackResponses(wb))
	b.WriteString(`<Commands>`)
	for _, a := range adds {
		b.WriteString(`<Add>`)
		fmt.Fprintf(&b, `<ServerId>%s</ServerId>`, xmlEscape(a.ServerID))
		b.WriteString(`<ApplicationData>`)
		fmt.Fprintf(&b, `<Calendar:Subject xmlns:Calendar="Calendar:">%s</Calendar:Subject>`, xmlEscape(a.Subject))
		if a.LocationXML != "" {
			b.WriteString(a.LocationXML)
		} else if a.Location != "" {
			fmt.Fprintf(&b, `<Calendar:Location xmlns:Calendar="Calendar:">%s</Calendar:Location>`, xmlEscape(a.Location))
		}
		if a.StartTime != "" {
			fmt.Fprintf(&b, `<Calendar:StartTime xmlns:Calendar="Calendar:">%s</Calendar:StartTime>`, xmlEscape(calendarWireTime(a.StartTime)))
		}
		if a.EndTime != "" {
			fmt.Fprintf(&b, `<Calendar:EndTime xmlns:Calendar="Calendar:">%s</Calendar:EndTime>`, xmlEscape(calendarWireTime(a.EndTime)))
		}
		fmt.Fprintf(&b, `<Calendar:UID xmlns:Calendar="Calendar:">%s</Calendar:UID>`, xmlEscape(a.UID))
		fmt.Fprintf(&b, `<Calendar:AllDayEvent xmlns:Calendar="Calendar:">%d</Calendar:AllDayEvent>`, bool01(a.AllDay))
		b.WriteString(a.MeetingXML)
		b.WriteString(a.AttachmentsXML)
		fmt.Fprintf(&b, `<Body xmlns="AirSyncBase:"><Type>1</Type><EstimatedDataSize>%d</EstimatedDataSize><Truncated>0</Truncated><Data>%s</Data></Body>`, len([]byte(a.Body)), xmlEscape(a.Body))
		b.WriteString(`</ApplicationData></Add>`)
	}
	b.WriteString(`</Commands></Collection></Collections></Sync>`)
	return b.String()
}

func renderContactsSyncXML(syncKey, collectionID string, adds []contactAdd, wb []writebackResult) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>`)
	b.WriteString(`<Sync xmlns="AirSync:"><Collections><Collection>`)
	fmt.Fprintf(&b, `<Class>Contacts</Class><SyncKey>%s</SyncKey>`, xmlEscape(syncKey))
	fmt.Fprintf(&b, `<CollectionId>%s</CollectionId>`, xmlEscape(collectionID))
	b.WriteString(`<Status>1</Status>`)
	b.WriteString(renderWritebackResponses(wb))
	b.WriteString(`<Commands>`)
	for _, a := range adds {
		b.WriteString(`<Add>`)
		fmt.Fprintf(&b, `<ServerId>%s</ServerId>`, xmlEscape(a.ServerID))
		b.WriteString(`<ApplicationData>`)
		fmt.Fprintf(&b, `<Contacts:FileAs xmlns:Contacts="Contacts:">%s</Contacts:FileAs>`, xmlEscape(a.FileAs))
		if a.FirstName != "" {
			fmt.Fprintf(&b, `<Contacts:FirstName xmlns:Contacts="Contacts:">%s</Contacts:FirstName>`, xmlEscape(a.FirstName))
		}
		if a.LastName != "" {
			fmt.Fprintf(&b, `<Contacts:LastName xmlns:Contacts="Contacts:">%s</Contacts:LastName>`, xmlEscape(a.LastName))
		}
		if a.Email1 != "" {
			fmt.Fprintf(&b, `<Contacts:Email1Address xmlns:Contacts="Contacts:">%s</Contacts:Email1Address>`, xmlEscape(a.Email1))
		}
		if a.Mobile != "" {
			fmt.Fprintf(&b, `<Contacts:MobilePhoneNumber xmlns:Contacts="Contacts:">%s</Contacts:MobilePhoneNumber>`, xmlEscape(a.Mobile))
		}
		b.WriteString(`</ApplicationData></Add>`)
	}
	b.WriteString(`</Commands></Collection></Collections></Sync>`)
	return b.String()
}

type icalEvent struct {
	Description string
	Summary     string
	Location    string
	Start       string
	End         string
	AllDay      bool
}

func parseICalEvent(data string) icalEvent {
	parsed, _ := calutil.ParseICS(data)
	return parsedICalEvent(parsed)
}

func parsedICalEvent(parsed calutil.ParseResult) icalEvent {
	ev := icalEvent{Description: parsed.Description, Summary: parsed.Summary, Location: parsed.Location, AllDay: parsed.AllDay}
	if parsed.Start != nil {
		ev.Start = parsed.Start.UTC().Format("20060102T150405Z")
	}
	if parsed.End != nil {
		ev.End = parsed.End.UTC().Format("20060102T150405Z")
	}
	return ev
}

type vcardFields struct {
	FN, FirstName, LastName, MiddleName, Email, Email2, Tel, HomeTel, WorkTel, Org, Title string
}

func parseVCard(data string) vcardFields {
	var c vcardFields
	for _, line := range unfoldICS(data) {
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "FN"):
			c.FN = icsValue(line)
		case strings.HasPrefix(upper, "N:") || strings.HasPrefix(upper, "N;"):
			parts := strings.Split(icsValue(line), ";")
			if len(parts) > 0 {
				c.LastName = parts[0]
			}
			if len(parts) > 1 {
				c.FirstName = parts[1]
			}
		case strings.HasPrefix(upper, "ORG"):
			c.Org = icsValue(line)
		case strings.HasPrefix(upper, "TITLE"):
			c.Title = icsValue(line)
		case strings.HasPrefix(upper, "EMAIL"):
			v := icsValue(line)
			if c.Email == "" {
				c.Email = v
			} else if c.Email2 == "" {
				c.Email2 = v
			}
		case strings.HasPrefix(upper, "TEL"):
			v := icsValue(line)
			switch {
			case strings.Contains(upper, "TYPE=HOME"):
				c.HomeTel = v
			case strings.Contains(upper, "TYPE=WORK"):
				c.WorkTel = v
			case strings.Contains(upper, "TYPE=CELL"), c.Tel == "":
				c.Tel = v
			}
		}
	}
	if card, err := vcard.NewDecoder(strings.NewReader(data)).Decode(); err == nil {
		c.FN = card.PreferredValue(vcard.FieldFormattedName)
		if name := card.Name(); name != nil {
			c.FirstName = name.GivenName
			c.LastName = name.FamilyName
			c.MiddleName = name.AdditionalName
		}
	}
	if c.FN == "" || (c.FN == c.Org && (c.FirstName != "" || c.LastName != "")) {
		c.FN = strings.TrimSpace(strings.Join(strings.Fields(c.FirstName+" "+c.MiddleName+" "+c.LastName), " "))
	}

	return c
}

func unfoldICS(data string) []string {
	raw := strings.ReplaceAll(data, "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	var out []string
	for _, line := range lines {
		if (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) && len(out) > 0 {
			out[len(out)-1] += strings.TrimLeft(line, " \t")
			continue
		}
		out = append(out, line)
	}
	return out
}

func icsValue(line string) string {
	i := strings.IndexByte(line, ':')
	if i < 0 {
		return ""
	}
	return strings.TrimSpace(line[i+1:])
}

func normalizeICSDate(v string, dateOnly bool) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", dateOnly
	}
	if dateOnly || (len(v) == 8 && !strings.Contains(v, "T")) {
		if t, err := time.Parse("20060102", v); err == nil {
			return t.Format("2006-01-02T00:00:00.000Z"), true
		}
	}
	clean := strings.TrimSuffix(v, "Z")
	if t, err := time.Parse("20060102T150405", clean); err == nil {
		return t.UTC().Format("2006-01-02T15:04:05.000Z"), false
	}
	return v, dateOnly
}

// Calendar namespace dates use Compact DateTime, unlike AirSyncBase.InstanceId.
func formatCalendarTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format("20060102T150405Z")
}

func formatASTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func extractClass(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	if body[0] == wbxmlVersion {
		return extractWBXMLTagString(body, "Class")
	}
	return extractTag(string(body), "Class")
}

func calendarWireTime(value string) string {
	if t := parseASTime(value); t != nil {
		return t.UTC().Format("20060102T150405Z")
	}
	return value
}

func renderMailConversation(a syncAdd) string {
	if a.ConversationID == "" || a.ConversationIndex == "" {
		return ""
	}
	return fmt.Sprintf(`<ConversationId xmlns="Email2:">%s</ConversationId><ConversationIndex xmlns="Email2:">%s</ConversationIndex>`, a.ConversationID, a.ConversationIndex)
}
