// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/emersion/go-vcard"
	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/noteutil"
	"github.com/tayga/tms/internal/storage"
)

type mapiPIMEdit struct {
	version string
	values  map[uint32]mapiDraftValue
}

func (e *mapiPIMEdit) size() int {
	var size int
	for _, value := range e.values {
		size += len(value.text) + len(value.raw)
	}
	return size
}

func (b *mapiROPBatch) pimWritable(ctx context.Context, folder mapiFolder) bool {
	if folder.kind == kindTasks {
		return false
	}
	if !folder.shared {
		return folder.owner == b.user.ID && folder.kind != kindMail
	}
	if !mapiCheckFolderAccess(ctx, b.store, b.user, folder) {
		return false
	}
	switch folder.kind {
	case kindCalendar:
		rights, err := b.store.CalendarRightsForUser(ctx, folder.collection, b.user.ID)
		return err == nil && rights == "write"
	case kindNotes:
		rights, err := b.store.NoteFolderRightsForUser(ctx, folder.collection, b.user.ID)
		return err == nil && rights == "write"
	default:
		return false
	}
}

func (b *mapiROPBatch) createPIM(ctx context.Context, output int, logon byte, folder mapiFolder) []byte {
	if !b.pimWritable(ctx, folder) {
		return mapiROPResult(ropCreateMessage, output, mapiAccessDenied)
	}
	object := mapiObject{kind: mapiPIMObject, logon: logon, folder: folder.fid,
		pimID: storage.NewID(), pimEdit: &mapiPIMEdit{}}
	status := b.addHandle(output, object)
	out := mapiROPResult(ropCreateMessage, output, status)
	if status == 0 {
		return append(out, 0)
	}
	return out
}

func (b *mapiROPBatch) setPIMProperties(ctx context.Context, r *mapiReader, handle uint32, index int, object mapiObject) []byte {
	block := mapiReader{data: r.take(int(r.number(2)))}
	folder := b.tree.folders[object.folder]
	if object.pimEdit == nil || !b.pimWritable(ctx, folder) {
		return mapiROPResult(ropSetProperties, index, mapiAccessDenied)
	}
	count := int(block.number(2))
	if count > mapiMaxColumns || count > len(block.data)/4 {
		return mapiROPResult(ropSetProperties, index, mapiBadROP)
	}
	next := *object.pimEdit
	next.values = make(map[uint32]mapiDraftValue, len(next.values)+count)
	maps.Copy(next.values, object.pimEdit.values)
	out := append(mapiROPResult(ropSetProperties, index, 0), 0, 0)
	var problems uint16
	for i := 0; i < count; i++ {
		tag := uint32(block.number(4))
		value := mapiReadDraftValue(&block, uint16(tag), 1252)
		if block.bad {
			return mapiROPResult(ropSetProperties, index, mapiNotSupported)
		}
		if uint16(tag) == 0x001e {
			tag = tag&0xffff0000 | 0x001f
		}
		if !mapiPIMWriteProperty(folder.kind, tag, value) {
			out = binary.LittleEndian.AppendUint16(out, uint16(i))
			out = append(out, mapiWords(tag, mapiNotSupported)...)
			problems++
			continue
		}
		value.raw = bytes.Clone(value.raw)
		next.values[tag] = value
	}
	if block.bad || len(block.data) != 0 {
		return mapiROPResult(ropSetProperties, index, mapiBadROP)
	}
	if next.size()+b.draftMemory(handle) > mapiMaxDraftBytes {
		return mapiROPResult(ropSetProperties, index, mapiOutOfMemory)
	}
	binary.LittleEndian.PutUint16(out[6:], problems)
	object.pimEdit = &next
	b.handles[handle] = object
	return out
}

func mapiPIMWriteProperty(kind collectionKind, tag uint32, value mapiDraftValue) bool {
	switch tag {
	case 0x001a001f:
		return strings.EqualFold(value.text, mapiCollectionClass(kind, false))
	case 0x0037001f:
		return true
	}
	switch kind {
	case kindCalendar:
		switch tag {
		case 0x1000001f, 0x8208001f, 0x0e1d001f, 0x85160040, 0x85170040, 0x00600040, 0x00610040, 0x820d0040, 0x820e0040, 0x8215000b:
			return true
		}
	case kindContacts:
		switch tag {
		case 0x3001001f, 0x3a06001f, 0x3a11001f, 0x3a44001f, 0x3a16001f, 0x3a17001f, 0x8083001f:
			return true
		}
	case kindNotes:
		switch tag {
		case 0x1000001f, 0x10130102:
			return true
		case 0x8b000003:
			return binary.LittleEndian.Uint32(value.raw) <= 4
		}
	}
	return false
}

func (b *mapiROPBatch) deferPIMSave(ctx context.Context, responseIndex, input int, handle uint32, object mapiObject) []byte {
	if object.pimEdit == nil || !b.pimWritable(ctx, b.tree.folders[object.folder]) {
		return mapiROPResult(ropSaveChangesMessage, responseIndex, mapiAccessDenied)
	}
	b.effects = append(b.effects, mapiWriteEffect{apply: func(ctx context.Context) uint32 {
		return b.commitPIM(ctx, handle, object)
	}})
	out := append(mapiROPResult(ropSaveChangesMessage, responseIndex, 0), byte(input))
	return binary.LittleEndian.AppendUint64(out, b.objectMessageID(object, object.pimID))
}

func (b *mapiROPBatch) commitPIM(ctx context.Context, handle uint32, object mapiObject) uint32 {
	folder := b.tree.folders[object.folder]
	if !b.pimWritable(ctx, folder) {
		return mapiAccessDenied
	}
	if imported := object.imported; imported != nil {
		lock := b.syncLock()
		lock.Lock()
		defer lock.Unlock()
		if imported.create != nil {
			if status := b.checkReplicaCreate(ctx, imported.create); status != 0 {
				return status
			}
		} else if imported.conflict {
			if b.syncConflictExists(ctx, folder, object.pimID) {
				return mapiSyncIgnore
			}
			edit := *object.pimEdit
			edit.values = make(map[uint32]mapiDraftValue, len(object.pimEdit.values)+1)
			maps.Copy(edit.values, object.pimEdit.values)
			tag := uint32(0x0037001f)
			if folder.kind == kindContacts {
				tag = 0x3001001f
			}
			value := edit.values[tag]
			if value.text == "" {
				value = edit.values[0x0037001f]
			}
			value.text = mapiConflictPrefix + value.text
			edit.values[tag] = value
			object.pimEdit = &edit
		}
	}
	base := object.pimEdit.version
	if version, ok := b.pimVersions[handle]; ok {
		base = version
	}
	var err error
	if folder.collection == "" {
		folder, err = b.createPIMCollection(ctx, folder)
		if err != nil {
			return mapiCallFailed
		}
	}
	var version string
	ctx = b.withSyncImport(ctx, object)
	switch folder.kind {
	case kindCalendar:
		version, err = b.writePIMCalendar(ctx, folder, object.pimID, base, object.pimEdit.values)
	case kindContacts:
		version, err = b.writePIMContact(ctx, folder, object.pimID, base, object.pimEdit.values)
	case kindNotes:
		version, err = b.writePIMNote(ctx, folder, object.pimID, base, object.pimEdit.values)
	}
	if errors.Is(err, storage.ErrCalendarConflict) || errors.Is(err, storage.ErrNoteConflict) || errors.Is(err, storage.ErrMessageChanged) {
		return mapiMessageChanged
	}
	if errors.Is(err, storage.ErrUnauthorized) {
		return mapiAccessDenied
	}
	if err != nil {
		return mapiCallFailed
	}
	if b.pimVersions == nil {
		b.pimVersions = make(map[uint32]string)
	}
	if receipt := object.imported; receipt != nil && receipt.create != nil {
		if b.cachedMessages == nil {
			b.cachedMessages = make(map[string]uint64)
		}
		b.cachedMessages[object.pimID] = receipt.create.Key
	}
	b.acknowledgeSyncImport(ctx, object)
	b.pimVersions[handle] = version
	if current, ok := b.handles[handle]; ok {
		next := *current.pimEdit
		next.version = version
		if current.pimEdit == object.pimEdit {
			next.values = nil
		}
		current.pimEdit = &next
		current.imported = nil
		b.handles[handle] = current
	}
	b.rememberObject(folder.fid, object.pimID)
	return 0
}

func (b *mapiROPBatch) createPIMCollection(ctx context.Context, folder mapiFolder) (mapiFolder, error) {
	switch folder.kind {
	case kindCalendar:
		cal, err := b.store.EnsureCalendar(ctx, b.user.ID, "default", folder.name)
		if err != nil {
			return folder, err
		}
		folder.collection = cal.ID
	case kindContacts:
		book, err := b.store.EnsureAddressBook(ctx, b.user.ID, "default", folder.name)
		if err != nil {
			return folder, err
		}
		folder.collection = book.ID
	case kindNotes:
		notes, err := b.store.EnsureNoteFolder(ctx, b.user.ID, "notes", folder.name)
		if err != nil {
			return folder, err
		}
		folder.collection = notes.ID
	}
	tree := *b.tree
	tree.folders = maps.Clone(tree.folders)
	tree.folders[folder.fid] = folder
	b.tree = &tree
	return folder, nil
}

func mapiReadFileTime(value []byte) *time.Time {
	ticks := binary.LittleEndian.Uint64(value)
	const maxFileTime = 2650467743999999999 // 9999-12-31 UTC.
	if ticks == 0 || ticks > maxFileTime {
		return nil
	}
	t := time.Unix(int64(ticks/10_000_000)-11644473600, int64(ticks%10_000_000)*100).UTC()
	return &t
}

func (b *mapiROPBatch) writePIMCalendar(ctx context.Context, folder mapiFolder, id, version string, values map[uint32]mapiDraftValue) (string, error) {
	object := &storage.CalendarObject{ID: id, CalendarID: folder.collection, UID: id, HrefName: id + ".ics", Component: "VEVENT", CreateOnly: version == ""}
	event := calutil.Event{UID: id}
	if version != "" {
		current, err := b.store.GetCalendarObjectByID(ctx, id)
		if err != nil || current.CalendarID != folder.collection || current.ETag != version {
			return "", storage.ErrCalendarConflict
		}
		if folder.shared && calutil.HasPrivateEvents(current.Data) {
			return "", storage.ErrUnauthorized
		}
		decoded, err := calutil.ParseICS(current.Data)
		if err != nil {
			return "", err
		}
		event = decoded.Event
		object = current
		object.ExpectedETag, object.StrictETag = version, true
	}
	if value, ok := values[0x0037001f]; ok {
		event.Summary = value.text
	} else if value, ok := values[0x0e1d001f]; ok {
		event.Summary = value.text
	}
	if value, ok := values[0x1000001f]; ok {
		event.Description = value.text
	}
	if value, ok := values[0x8208001f]; ok {
		event.Location = value.text
	}
	if value, ok := values[0x8215000b]; ok {
		event.AllDay = value.raw[0] != 0
	}
	for _, tag := range []uint32{0x85160040, 0x00600040, 0x820d0040} {
		if value, ok := values[tag]; ok {
			event.Start = mapiReadFileTime(value.raw)
		}
	}
	for _, tag := range []uint32{0x85170040, 0x00610040, 0x820e0040} {
		if value, ok := values[tag]; ok {
			event.End = mapiReadFileTime(value.raw)
		}
	}
	if event.Start == nil || event.End == nil || event.End.Before(*event.Start) {
		return "", errors.New("invalid calendar interval")
	}
	body, err := calutil.BuildSimpleVEVENT(event)
	if err != nil {
		return "", err
	}
	object.Data, object.DTStart, object.DTEnd = body, event.Start, event.End
	saved, err := b.store.SaveCalendarClientObject(ctx, b.user.ID, object)
	if err != nil {
		return "", err
	}
	return saved.ETag, nil
}

func (b *mapiROPBatch) writePIMContact(ctx context.Context, folder mapiFolder, id, version string, values map[uint32]mapiDraftValue) (string, error) {
	card := vcard.Card{}
	card.SetValue(vcard.FieldVersion, "3.0")
	card.SetValue(vcard.FieldUID, id)
	obj := &storage.AddressObject{ID: id, AddressBookID: folder.collection, UID: id, HrefName: id + ".vcf"}
	if version != "" {
		current, err := b.store.GetAddressObjectByID(ctx, id)
		if err != nil || current.AddressBookID != folder.collection || current.ETag != version {
			return "", storage.ErrMessageChanged
		}
		card, err = vcard.NewDecoder(strings.NewReader(current.Data)).Decode()
		if err != nil {
			return "", err
		}
		obj = current
	}
	name := card.Name()
	if name == nil {
		name = &vcard.Name{}
	}
	for _, field := range []struct {
		tag    uint32
		target *string
	}{{0x3a06001f, &name.GivenName}, {0x3a11001f, &name.FamilyName}, {0x3a44001f, &name.AdditionalName}} {
		if value, ok := values[field.tag]; ok {
			*field.target = value.text
		}
	}
	card.SetName(name)
	for _, item := range []struct {
		tag   uint32
		field string
	}{{0x0037001f, vcard.FieldFormattedName}, {0x3001001f, vcard.FieldFormattedName},
		{0x3a16001f, vcard.FieldOrganization}, {0x3a17001f, vcard.FieldTitle}, {0x8083001f, vcard.FieldEmail}} {
		if value, ok := values[item.tag]; ok {
			fields := card[item.field]
			if len(fields) == 0 || item.field != vcard.FieldEmail {
				card.SetValue(item.field, value.text)
			} else {
				fields[0].Value = value.text
			}
		}
	}
	if card.Value(vcard.FieldFormattedName) == "" {
		card.SetValue(vcard.FieldFormattedName, strings.TrimSpace(name.GivenName+" "+name.FamilyName))
	}
	var output bytes.Buffer
	if err := vcard.NewEncoder(&output).Encode(card); err != nil {
		return "", err
	}
	obj.Data = output.String()
	if version != "" {
		writer, ok := b.store.(interface {
			UpdateAddressObjectIfMatch(context.Context, *storage.AddressObject, string) error
		})
		if !ok {
			return "", storage.ErrUnauthorized
		}
		if err := writer.UpdateAddressObjectIfMatch(ctx, obj, version); err != nil {
			return "", err
		}
		return obj.ETag, nil
	}
	saved, err := b.store.UpsertAddressObject(ctx, obj)
	if err != nil {
		return "", err
	}
	return saved.ETag, nil
}

func (b *mapiROPBatch) writePIMNote(ctx context.Context, folder mapiFolder, id, version string, values map[uint32]mapiDraftValue) (string, error) {
	item := &storage.NoteItem{ID: id, FolderID: folder.collection, UserID: folder.owner, Color: "yellow"}
	item.DocumentJSON = noteutil.MarshalDocumentJSON(noteutil.EmptyDoc())
	if version != "" {
		current, err := b.store.GetNoteItemByID(ctx, id)
		if err != nil || current.FolderID != folder.collection || current.UserID != folder.owner || current.ETag != version || current.Archived {
			return "", storage.ErrNoteConflict
		}
		item = current
	}
	if value, ok := values[0x0037001f]; ok {
		item.Title = value.text
	}
	if value, ok := values[0x8b000003]; ok {
		item.Color = [...]string{"blue", "green", "pink", "yellow", "white"}[binary.LittleEndian.Uint32(value.raw)]
	}
	var body noteutil.Node
	if value, ok := values[0x10130102]; ok {
		var err error
		body, err = noteutil.DocumentFromSyncHTML(string(value.raw))
		if err != nil {
			return "", err
		}
	} else if value, ok := values[0x1000001f]; ok {
		body = noteutil.DocumentFromText(value.text)
	}
	if body.Type != "" {
		if err := noteutil.ValidateSyncReplacement(noteutil.ParseDocumentJSON(item.DocumentJSON), body); err != nil {
			return "", err
		}
		item.DocumentJSON = noteutil.MarshalDocumentJSON(body)
		item.BodyHTML, item.BodyText = noteutil.DeriveBodies(item.DocumentJSON)
	}
	if version != "" {
		if err := b.store.UpdateNoteItem(ctx, item); err != nil {
			return "", err
		}
		return item.ETag, nil
	}
	saved, err := b.store.CreateNoteItem(ctx, item)
	if err != nil {
		return "", err
	}
	return saved.ETag, nil
}
