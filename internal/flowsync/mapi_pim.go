// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"strconv"
	"strings"
	"time"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/storage"
)

type mapiPIMRecord struct {
	id, title, text, html, version string
	created, updated               time.Time
	event                          calutil.ParseResult
	contact                        vcardFields
	task                           *storage.Task
	color, busy                    uint32
}

func mapiCollectionClass(kind collectionKind, folder bool) string {
	switch kind {
	case kindCalendar:
		if folder {
			return "IPF.Appointment"
		}
		return "IPM.Appointment"
	case kindContacts:
		if folder {
			return "IPF.Contact"
		}
		return "IPM.Contact"
	case kindNotes:
		if folder {
			return "IPF.StickyNote"
		}
		return "IPM.StickyNote"
	case kindTasks:
		if folder {
			return "IPF.Task"
		}
		return "IPM.Task"
	default:
		if folder {
			return "IPF.Note"
		}
		return "IPM.Note"
	}
}

func (b *mapiROPBatch) pimIDsForFolder(ctx context.Context, folder mapiFolder) ([]string, bool) {
	if !b.folderAllowed(ctx, folder) {
		return nil, false
	}
	if folder.collection == "" {
		return nil, true
	}
	if ids, exists := b.pimIDs[folder.fid]; exists {
		return ids, true
	}
	var ids []string
	switch folder.kind {
	case kindCalendar:
		events, err := b.store.ListCalendarObjects(ctx, folder.collection)
		if err != nil {
			return nil, false
		}
		for _, event := range events {
			if event.CalendarID == folder.collection && (event.Component == "" || event.Component == "VEVENT") &&
				(!folder.shared || !calutil.HasPrivateEvents(event.Data)) {
				ids = append(ids, event.ID)
			}
		}
	case kindContacts:
		contacts, err := b.store.ListAddressObjects(ctx, folder.collection)
		if err != nil {
			return nil, false
		}
		for _, item := range contacts {
			if item.AddressBookID == folder.collection {
				ids = append(ids, item.ID)
			}
		}
	case kindNotes:
		notes, err := b.store.ListNoteItemsInFolder(ctx, folder.collection, false)
		if err != nil {
			return nil, false
		}
		for _, item := range notes {
			if item.UserID == folder.owner && item.FolderID == folder.collection && !item.Archived {
				ids = append(ids, item.ID)
			}
		}
	case kindTasks:
		tasks, err := b.store.ListTasks(ctx, folder.owner)
		if err != nil {
			return nil, false
		}
		for _, task := range tasks {
			ids = append(ids, task.ID)
		}
	}
	if b.pimIDs == nil {
		b.pimIDs = make(map[uint64][]string)
	}
	b.pimIDs[folder.fid] = ids
	return ids, true
}

func (b *mapiROPBatch) loadPIM(ctx context.Context, folder mapiFolder, id string) *mapiPIMRecord {
	if !b.folderAllowed(ctx, folder) || folder.collection == "" {
		return nil
	}
	switch folder.kind {
	case kindCalendar:
		item, err := b.store.GetCalendarObjectByID(ctx, id)
		if err != nil || item.CalendarID != folder.collection || folder.shared && calutil.HasPrivateEvents(item.Data) {
			return nil
		}
		event, err := calutil.ParseICS(item.Data)
		if err != nil {
			return nil
		}
		if event.Start == nil {
			event.Start = item.DTStart
		}
		if event.End == nil {
			event.End = item.DTEnd
		}
		busy := uint32(2)
		switch {
		case strings.EqualFold(davTextProperty(item.Data, "TRANSP"), "TRANSPARENT"), strings.EqualFold(event.Status, "CANCELLED"):
			busy = 0
		case strings.EqualFold(event.Status, "TENTATIVE"):
			busy = 1
		}
		return &mapiPIMRecord{id: id, title: event.Summary, text: event.Description, version: item.ETag, updated: item.UpdatedAt, event: event, busy: busy}
	case kindContacts:
		item, err := b.store.GetAddressObjectByID(ctx, id)
		if err != nil || item.AddressBookID != folder.collection {
			return nil
		}
		contact := parseVCard(item.Data)
		return &mapiPIMRecord{id: id, title: contact.FN, version: item.ETag, updated: item.UpdatedAt, contact: contact}
	case kindNotes:
		item, err := b.store.GetNoteItemByID(ctx, id)
		if err != nil || item.FolderID != folder.collection || item.UserID != folder.owner || item.Archived {
			return nil
		}
		color := uint32(3)
		switch strings.ToLower(item.Color) {
		case "blue":
			color = 0
		case "green":
			color = 1
		case "pink":
			color = 2
		case "white":
			color = 4
		}
		return &mapiPIMRecord{id: id, title: item.Title, text: item.BodyText, html: item.BodyHTML, version: item.ETag,
			created: item.CreatedAt, updated: item.UpdatedAt, color: color}
	case kindTasks:
		task, err := b.store.GetTask(ctx, folder.owner, id)
		if err != nil {
			return nil
		}
		return &mapiPIMRecord{id: id, title: task.Title, text: task.Body, version: strconv.FormatInt(task.Revision, 10), task: task}
	}
	return nil
}

func (b *mapiROPBatch) pimProperty(folder mapiFolder, item *mapiPIMRecord, tag uint32) []byte {
	if item == nil {
		return nil
	}
	kind := uint16(tag)
	mid := b.messageID(item.id)
	switch tag >> 16 {
	case 0x001a:
		return mapiTextProperty(kind, mapiCollectionClass(folder.kind, false))
	case 0x0037, 0x0e1d, 0x3001:
		return mapiTextProperty(kind, item.title)
	}
	switch tag {
	case 0x0e070003:
		return mapiWords(1) // Non-mail items are shown as read.
	case 0x0fff0102:
		entry := b.storeEntryID(7, folder.fid)
		return mapiBinaryProperty(b.appendEntryReplica(entry, mid))
	case 0x0e090102:
		return mapiBinaryProperty(b.folderEntryID(folder.fid))
	case fxSourceKey:
		return mapiBinaryProperty(mapiXID(b.syncReplica(), mapiGlobalCounter(mid)))
	case fxParentSource:
		return mapiBinaryProperty(mapiXID(b.syncReplica(), mapiGlobalCounter(folder.fid)))
	case 0x67480014:
		return binary.LittleEndian.AppendUint64(nil, folder.fid)
	case 0x674a0014:
		return binary.LittleEndian.AppendUint64(nil, mid)
	case 0x30070040:
		if !item.created.IsZero() {
			return mapiFileTime(item.created)
		}
	case 0x30080040:
		return mapiFileTime(item.updated)
	case 0x1000001f:
		if len(item.text) <= 12<<10 {
			return mapiUnicode(nil, item.text)
		}
	case 0x10130102:
		if item.html != "" && len(item.html) <= 12<<10 {
			return mapiBinaryProperty([]byte(item.html))
		}
	}
	switch folder.kind {
	case kindCalendar:
		return mapiAppointmentProperty(item, tag)
	case kindContacts:
		return mapiContactProperty(item.contact, tag)
	case kindNotes:
		if tag == 0x8b000003 {
			return mapiWords(item.color)
		}
	case kindTasks:
		return mapiTaskProperty(item.task, tag)
	}
	return nil
}

func mapiAppointmentProperty(item *mapiPIMRecord, tag uint32) []byte {
	event := item.event
	switch tag & 0xffff0000 {
	case 0x82080000:
		return mapiTextProperty(uint16(tag), event.Location)
	}
	switch tag {
	case 0x00600040, 0x820d0040:
		if event.Start != nil {
			return mapiFileTime(*event.Start)
		}
	case 0x00610040, 0x820e0040:
		if event.End != nil {
			return mapiFileTime(*event.End)
		}
	case 0x82050003:
		return mapiWords(item.busy)
	case 0x8215000b:
		if event.AllDay {
			return []byte{1}
		}
		return []byte{0}
	}
	return nil
}

func mapiContactProperty(contact vcardFields, tag uint32) []byte {
	var value string
	switch tag >> 16 {
	case 0x3a06:
		value = contact.FirstName
	case 0x3a11:
		value = contact.LastName
	case 0x3a44:
		value = contact.MiddleName
	case 0x3a16:
		value = contact.Org
	case 0x3a17:
		value = contact.Title
	case 0x3a08:
		value = contact.WorkTel
	case 0x3a09:
		value = contact.HomeTel
	case 0x3a1c:
		value = contact.Tel
	case 0x8005, 0x8080:
		value = contact.FN
	case 0x3003, 0x39fe, 0x8083:
		value = contact.Email
	case 0x8093:
		value = contact.Email2
	case 0x3002, 0x8082:
		if contact.Email != "" {
			value = "SMTP"
		}
	default:
		return nil
	}
	return mapiTextProperty(uint16(tag), value)
}

func mapiFileTime(t time.Time) []byte {
	const windowsEpoch = 11644473600
	if t.IsZero() || t.Unix() < -windowsEpoch {
		return nil
	}
	ticks := uint64(t.Unix()+windowsEpoch)*10_000_000 + uint64(t.Nanosecond()/100)
	return binary.LittleEndian.AppendUint64(nil, ticks)
}
