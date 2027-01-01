// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/tayga/tms/internal/storage"
)

const (
	mapiAppointmentEntryID      = 0x36d00102
	mapiContactEntryID          = 0x36d10102
	mapiJournalEntryID          = 0x36d20102
	mapiNoteEntryID             = 0x36d30102
	mapiTaskEntryID             = 0x36d40102
	mapiDraftsEntryID           = 0x36d70102
	mapiAdditionalRenEntryIDsEx = 0x36d90102
	mapiNetFolderFlags          = 0x36de0003
	mapiComputedProperty        = 0x8004011a
	mapiMaxFolderPropertySize   = 12 << 10
	mapiOSTID                   = 0x7c040102
)

func (b *mapiROPBatch) specialFolderEntryID(folder mapiFolder, tag uint32) []byte {
	if folder.fid != b.tree.special[0] && folder.fid != b.tree.special[4] {
		return nil
	}
	var fid uint64
	switch tag {
	case mapiAppointmentEntryID:
		fid = b.tree.defaults[kindCalendar]
	case mapiContactEntryID:
		fid = b.tree.defaults[kindContacts]
	case mapiJournalEntryID:
		fid = b.tree.childByName(b.tree.special[3], "Journal").fid
	case mapiNoteEntryID:
		fid = b.tree.defaults[kindNotes]
	case mapiTaskEntryID:
		fid = b.tree.defaults[kindTasks]
	case mapiDraftsEntryID:
		fid = b.tree.drafts
	}
	if fid == 0 {
		return nil
	}
	return b.folderEntryID(fid)
}

func (b *mapiROPBatch) folderContainerClass(ctx context.Context, folder mapiFolder) string {
	if !folder.shared && folder.kind == kindMail {
		if value := b.readFolderProperty(ctx, folder.fid, 0x3613001f); value != nil {
			r := mapiReader{data: value}
			return mapiDraftString(&r, true, 1252)
		}
	}
	return mapiCollectionClass(folder.kind, true)
}

type mapiFolderPropertyStore interface {
	MAPIFolderProperty(context.Context, string, uint64, uint32) ([]byte, error)
	SetMAPIFolderProperties(context.Context, string, uint64, map[uint32][]byte) error
}

func (b *mapiROPBatch) folderPropertyWritable(folder mapiFolder, tag uint32) bool {
	if folder.shared || folder.fid == 0 {
		return false
	}
	switch tag {
	case 0x36da0102, 0x3004001f, mapiOSTID, mapiNetFolderFlags, 0x10f4000b, 0x3fe4000b, 0x3fe5000b:
		return true
	case 0x36d81102, mapiAdditionalRenEntryIDsEx, 0x36e41102:
		// Additional folder references and free/busy EntryIDs.
		return folder.fid == b.tree.special[0] || folder.fid == b.tree.special[4]
	default:
		return false
	}
}

func (b *mapiROPBatch) readFolderProperty(ctx context.Context, folder uint64, tag uint32) []byte {
	if value, ok := b.folderEdits[folder][tag]; ok {
		return value
	}
	if store, ok := b.store.(mapiFolderPropertyStore); ok {
		value, err := store.MAPIFolderProperty(ctx, b.user.ID, folder, tag)
		if err == nil {
			return value
		}
	}
	return nil
}

func (b *mapiROPBatch) stageFolderProperties(folder uint64, properties map[uint32][]byte) {
	if b.folderEdits == nil {
		b.folderEdits = make(map[uint64]map[uint32][]byte)
	}
	if b.folderEdits[folder] == nil {
		b.folderEdits[folder] = make(map[uint32][]byte)
	}
	for tag, value := range properties {
		b.folderEdits[folder][tag] = value
	}
}

func (b *mapiROPBatch) setFolderProperties(ctx context.Context, r *mapiReader, index int, object mapiObject) []byte {
	block := mapiReader{data: r.take(int(r.number(2)))}
	fid := object.folder
	if object.kind == mapiLogonObject {
		fid = b.tree.special[0]
	}
	folder := b.tree.folders[fid]
	if !b.folderAllowed(ctx, folder) {
		return mapiROPResult(ropSetProperties, index, mapiAccessDenied)
	}
	count := int(block.number(2))
	if count > mapiMaxColumns || count > len(block.data)/4 {
		return mapiROPResult(ropSetProperties, index, mapiBadROP)
	}
	store, canWrite := b.store.(mapiFolderPropertyStore)
	writes := make(map[uint32][]byte)
	out := binary.LittleEndian.AppendUint16(mapiROPResult(ropSetProperties, index, 0), 0)
	problems := uint16(0)
	for i := range count {
		tag := uint32(block.number(4))
		input := block.data
		mapiReadFolderProperty(&block, uint16(tag))
		if block.bad {
			return mapiROPResult(ropSetProperties, index, mapiBadROP)
		}
		value := input[:len(input)-len(block.data)]
		status := uint32(0)
		switch {
		case b.folderPropertyWritable(folder, tag) &&
			(object.kind == mapiFolderObject || tag == mapiAdditionalRenEntryIDsEx || tag == mapiOSTID):
			switch {
			case !canWrite:
				status = mapiCallFailed
			case len(value) > mapiMaxFolderPropertySize:
				status = mapiOutOfMemory
			default:
				writes[tag] = bytes.Clone(value)
			}
		case folder.shared:
			status = mapiAccessDenied
		default:
			current := b.property(ctx, object, tag)
			if current == nil {
				status = mapiNotSupported
			} else if !bytes.Equal(value, current) {
				status = mapiComputedProperty
			}
		}
		if trace, _ := ctx.Value(traceKey{}).(*requestTrace); trace != nil && len(trace.MAPIFolderProperties) < 16 {
			trace.MAPIFolderProperties = append(trace.MAPIFolderProperties, fmt.Sprintf("0x%08x:0x%08x", tag, status))
		}
		if status != 0 {
			out = binary.LittleEndian.AppendUint16(out, uint16(i))
			out = append(out, mapiWords(tag, status)...)
			problems++
		}
	}
	if block.bad || len(block.data) != 0 {
		return mapiROPResult(ropSetProperties, index, mapiBadROP)
	}
	if len(writes) != 0 {
		b.stageFolderProperties(fid, writes)
		b.effects = append(b.effects, mapiWriteEffect{apply: func(ctx context.Context) uint32 {
			if _, found := b.tree.folders[fid]; !found {
				return mapiNotFound
			}
			if err := store.SetMAPIFolderProperties(ctx, b.user.ID, fid, writes); err != nil {
				return mapiCallFailed
			}
			return 0
		}})
	}
	binary.LittleEndian.PutUint16(out[6:], problems)
	return out
}

func mapiReadFolderProperty(r *mapiReader, kind uint16) {
	if kind&0x1000 == 0 {
		mapiReadDraftValue(r, kind, 1252)
		return
	}
	count := r.number(4)
	if count > uint64(len(r.data)/2) {
		r.bad = true
		return
	}
	for range count {
		mapiReadDraftValue(r, kind&^0x1000, 1252)
		if r.bad {
			return
		}
	}
}

const (
	mapiLocalCommitTimeMax = 0x670a0040
	mapiDeletedCountTotal  = 0x670b0003
	mapiContentUnreadCount = 0x36030003
)

func (b *mapiROPBatch) associatedStatus(ctx context.Context, fid uint64) (int, time.Time, bool) {
	scope := associatedScope(fid)
	if fid == 0 || fid != b.tree.special[4] {
		return b.propertyItemStatus(ctx, fid, scope)
	}
	// Counts and the associated contents table must describe the same rows.
	db, ok := b.store.(associatedStore)
	f := b.tree.folders[fid]
	if !ok || f.shared || !b.folderAllowed(ctx, f) {
		return 0, time.Time{}, false
	}
	rows, err := db.MAPIAssociatedItems(ctx, b.user.ID, scope, 0)
	if err != nil {
		return 0, time.Time{}, false
	}
	var last time.Time
	for _, row := range rows {
		if stamp := time.UnixMilli(row.Modified); stamp.After(last) {
			last = stamp
		}
	}
	return len(rows) - b.inboxSettings(fid, rows).count, last, true
}

func (b *mapiROPBatch) propertyItemStatus(ctx context.Context, fid uint64, scope string) (int, time.Time, bool) {
	folder := b.tree.folders[fid]
	reader, ok := b.store.(interface {
		MAPIAssociatedStatus(context.Context, string, string) (int, time.Time, error)
	})
	if !ok || folder.shared || !b.folderAllowed(ctx, folder) {
		return 0, time.Time{}, false
	}
	count, stamp, err := reader.MAPIAssociatedStatus(ctx, b.user.ID, scope)
	return count, stamp, err == nil
}

func (b *mapiROPBatch) folderSyncProperty(ctx context.Context, f mapiFolder, tag uint32) []byte {
	if !b.folderAllowed(ctx, f) {
		return nil
	}
	if value, ok := b.folderEdits[f.fid][tag]; ok {
		return value
	}
	if tag == mapiContentUnreadCount {
		// Calendar, contact, task and note records are always read in syncItems.
		if f.kind != kindMail || f.mailbox == "" {
			return mapiWords(0)
		}
		reader, ok := b.store.(storage.MAPIMessageReader)
		if !ok {
			return nil
		}
		counts, err := reader.CountMAPIMessages(ctx, f.mailbox)
		if err != nil {
			return nil
		}
		unread := mapiWords(uint32(min(counts.Unread, math.MaxInt32)))
		b.stageFolderProperties(f.fid, map[uint32][]byte{tag: unread})
		return unread
	}
	if f.shared {
		return nil
	}
	var changed time.Time
	var deleted uint64
	var err error
	switch {
	case f.kind == kindMail && f.mailbox != "":
		reader, ok := b.store.(interface {
			MAPIMailboxStatus(context.Context, string, string) (time.Time, uint64, error)
		})
		if !ok {
			return nil
		}
		changed, deleted, err = reader.MAPIMailboxStatus(ctx, b.user.ID, f.mailbox)
		// MS-OXCFOLD 2.2.2.2.1.14. A new Inbox view can be the most
		// recent change even when no ordinary message has been delivered.
		if err == nil && f.fid == b.tree.special[4] {
			if _, last, ok := b.propertyItemStatus(ctx, f.fid, associatedScope(f.fid)); ok && last.After(changed) {
				changed = last
			}
		}
	case f.kind == kindMail && f.mailbox == "" && (slices.Contains(b.tree.special[:], f.fid) || b.tree.privateContents(f.fid)):
		// Include both hidden and regular configuration items.
		_, last, ok := b.associatedStatus(ctx, f.fid)
		if !ok {
			return nil
		}
		if b.tree.privateContents(f.fid) {
			_, regular, ok := b.propertyItemStatus(ctx, f.fid, privateContentsScope(f.fid))
			if !ok {
				return nil
			}
			if regular.After(last) {
				last = regular
			}
		}
		changed = b.user.CreatedAt
		if last.After(changed) {
			changed = last
		}
		if changed.IsZero() {
			return nil
		}
	case f.kind == kindTasks || f.kind == kindNotes && f.collection != "":
		reader, ok := b.store.(interface {
			MAPIPIMStatus(context.Context, string, string) (time.Time, uint64, error)
		})
		if !ok || f.owner != b.user.ID {
			return nil
		}
		var notes string
		if f.kind == kindNotes {
			notes = f.collection
		}
		changed, deleted, err = reader.MAPIPIMStatus(ctx, b.user.ID, notes)
	case f.kind == kindCalendar && f.collection != "":
		reader, ok := b.store.(interface {
			MAPICalendarStatus(context.Context, string, string) (time.Time, uint64, error)
		})
		if !ok {
			return nil
		}
		changed, deleted, err = reader.MAPICalendarStatus(ctx, b.user.ID, f.collection)
	case f.kind == kindContacts && f.collection != "":
		reader, ok := b.store.(interface {
			MAPIAddressBookStatus(context.Context, string, string) (time.Time, uint64, error)
		})
		if !ok {
			return nil
		}
		changed, deleted, err = reader.MAPIAddressBookStatus(ctx, b.user.ID, f.collection)
	default:
		return nil
	}
	if err != nil {
		return nil
	}
	b.stageFolderProperties(f.fid, map[uint32][]byte{
		mapiLocalCommitTimeMax: mapiFileTime(changed),
		mapiDeletedCountTotal:  mapiWords(uint32(min(deleted, math.MaxInt32))),
	})
	return b.folderEdits[f.fid][tag]
}
