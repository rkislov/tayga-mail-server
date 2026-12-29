// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"errors"

	"github.com/tayga/tms/internal/storage"
)

const ropSyncImportDeletes = 0x74

type mapiDeleteStore interface {
	DeleteMAPIMessages(context.Context, string, string, []*storage.Message, bool) error
	DeleteMAPIContact(context.Context, *storage.AddressObject) error
}

// Outlook may open a fresh collector before its next download. Only a
// new Deleted Items import whose exact change key was returned to this
// logon can supplement the uploaded CN set. Never infer it from the MID
// alone or from imported items in other folders.
func (b *mapiROPBatch) trashImportsFor(o mapiObject) map[uint64]uint64 {
	if b.tree == nil || o.folder == 0 || o.folder != b.tree.special[7] {
		return nil
	}
	for _, obj := range b.handles {
		if obj.kind == mapiLogonObject && obj.logon == o.logon {
			return obj.trashImports
		}
	}
	return nil
}

func (b *mapiROPBatch) syncImportDeletes(r *mapiReader, index int, object mapiObject) []byte {
	flags, props := byte(r.number(1)), r.number(2)
	if props != 1 || r.number(4) != 0x00001102 {
		r.bad = true
		return nil
	}
	count := int(r.number(4))
	if count < 0 || count > len(r.data)/2 {
		r.bad = true
		return nil
	}
	keys := make([]uint64, 0, min(count, 256))
	unique := make(map[uint64]bool)
	localReplica := b.syncReplica()
	for range count {
		xid := r.take(int(r.number(2)))
		if len(xid) != 22 {
			r.bad = true
			return nil
		}
		if len(keys) >= 256 {
			continue
		}
		if bytes.Equal(xid[:16], localReplica) {
			key := mapiWireCounter(xid[16:])
			if !unique[key] {
				keys = append(keys, key)
				unique[key] = true
			}
		}
	}
	reply := func(code uint32) []byte { return mapiROPResult(ropSyncImportDeletes, index, code) }
	if object.kind != mapiSyncObject || !object.sync.collector || object.sync.upload.tag != 0 {
		return reply(mapiInvalidObject)
	}
	if flags&^0x03 != 0 || count > 256 {
		return reply(mapiNotSupported)
	}
	hierarchy := flags&0x01 != 0
	if hierarchy != (object.sync.kind == mapiSyncHierarchy) {
		return reply(mapiInvalidObject)
	}
	if hierarchy {
		seen := object.sync.initial[mapiSyncSeen]
		b.effects = append(b.effects, mapiWriteEffect{apply: func(ctx context.Context) uint32 {
			return b.deleteSyncHierarchy(ctx, object.folder, keys, seen)
		}})
		return reply(0)
	}
	folder := b.tree.folders[object.folder]
	store, supported := b.store.(mapiDeleteStore)
	revisions, observed := b.store.(mapiLineageStore)
	if !supported || !observed || folder.kind != kindMail && len(keys) > 1 {
		return reply(mapiNotSupported)
	}
	seen := object.sync.initial[mapiSyncSeen]
	receipts := b.trashImportsFor(object)
	b.effects = append(b.effects, mapiWriteEffect{apply: func(ctx context.Context) uint32 {
		conflict := func(reason string) uint32 {
			if trace := traceRequestFromContext(ctx); trace != nil && len(trace.MAPIDeleteConflicts) < 8 {
				trace.MAPIDeleteConflicts = append(trace.MAPIDeleteConflicts, reason)
			}
			return mapiSyncConflict
		}
		if folder.kind == kindMail {
			lock := b.syncLock()
			lock.Lock()
			defer lock.Unlock()
		}
		if folder.shared || !mapiCheckFolderAccess(ctx, b.store, b.user, folder) {
			return mapiAccessDenied
		}
		if b.tree.privateContents(folder.fid) {
			db, ok := b.store.(interface {
				DeleteMAPIPrivateContents(context.Context, string, string, map[uint64]uint64) error
			})
			if !ok {
				return mapiNotSupported
			}
			scope := privateContentsScope(folder.fid)
			expected := make(map[uint64]uint64)
			for _, key := range keys {
				version, err := revisions.MAPISyncObserved(ctx, b.user.ID, scope, key)
				if errors.Is(err, storage.ErrNotFound) {
					continue
				}
				if err != nil {
					return mapiCallFailed
				}
				if !seen.has(version.Counter) {
					return conflict("private_version_not_seen")
				}
				expected[key] = version.Counter
			}
			err := db.DeleteMAPIPrivateContents(ctx, b.user.ID, scope, expected)
			if errors.Is(err, storage.ErrMessageChanged) {
				return conflict("private_concurrent_update")
			}
			if err != nil {
				return mapiCallFailed
			}
			return 0
		}
		scope := mapiSyncScope(mapiSyncContents, folder.fid)
		var messages []*storage.Message
		for _, key := range keys {
			remote, err := revisions.MAPISyncObserved(ctx, b.user.ID, scope, key)
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			if err != nil {
				return mapiCallFailed
			}
			if folder.kind == kindMail {
				msg, err := b.store.GetMessageByID(ctx, remote.ID)
				if errors.Is(err, storage.ErrNotFound) || err == nil &&
					(msg.MailboxID != folder.mailbox || storage.HasFlag(msg.Flags, `\Deleted`)) {
					continue
				}
				if err != nil {
					return mapiCallFailed
				}
				if storage.MAPIMessageRevision(msg) != remote.Revision {
					return conflict("revision_changed")
				}
				if !seen.has(remote.Counter) && (remote.Counter == 0 || receipts[key] != remote.Counter) {
					return conflict("version_not_seen")
				}
				messages = append(messages, msg)
				continue
			}
			if !b.pimWritable(ctx, folder) {
				return mapiAccessDenied
			}
			if !seen.has(remote.Counter) {
				return mapiSyncConflict
			}
			return b.deleteSyncPIM(ctx, store, folder, remote)
		}
		if len(messages) == 0 {
			return 0
		}
		hard := flags&0x02 != 0
		err := store.DeleteMAPIMessages(ctx, b.user.ID, folder.mailbox, messages, hard)
		if errors.Is(err, storage.ErrMessageChanged) {
			return conflict("concurrent_update")
		}
		if err != nil {
			return mapiCallFailed
		}
		for _, key := range keys {
			delete(receipts, key)
		}
		if hard && b.mail != nil {
			for _, msg := range messages {
				_ = b.mail.Delete(msg.FilePath)
			}
		}
		return 0
	}})
	return reply(0)
}

func (b *mapiROPBatch) deleteSyncPIM(ctx context.Context, store mapiDeleteStore, folder mapiFolder, remote storage.MAPISyncObserved) uint32 {
	var err error
	switch folder.kind {
	case kindCalendar:
		obj, load := b.store.GetCalendarObjectByID(ctx, remote.ID)
		if errors.Is(load, storage.ErrNotFound) {
			return 0
		}
		if load != nil {
			return mapiCallFailed
		}
		if obj.CalendarID != folder.collection || obj.ETag != remote.Revision {
			return mapiSyncConflict
		}
		err = b.store.DeleteCalendarMeeting(ctx, b.user.ID, obj)
	case kindContacts:
		obj, load := b.store.GetAddressObjectByID(ctx, remote.ID)
		if errors.Is(load, storage.ErrNotFound) {
			return 0
		}
		if load != nil {
			return mapiCallFailed
		}
		if obj.AddressBookID != folder.collection || obj.ETag != remote.Revision {
			return mapiSyncConflict
		}
		err = store.DeleteMAPIContact(ctx, obj)
	case kindNotes:
		obj, load := b.store.GetNoteItemByID(ctx, remote.ID)
		if errors.Is(load, storage.ErrNotFound) {
			return 0
		}
		if load != nil {
			return mapiCallFailed
		}
		if obj.FolderID != folder.collection || obj.UserID != b.user.ID || obj.ETag != remote.Revision {
			return mapiSyncConflict
		}
		err = b.store.DeleteNoteItemIfMatch(ctx, obj.ID, obj.ETag)
	default:
		return mapiNotSupported
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, storage.ErrCalendarConflict), errors.Is(err, storage.ErrNoteConflict), errors.Is(err, storage.ErrMessageChanged):
		return mapiSyncConflict
	case errors.Is(err, storage.ErrUnauthorized):
		return mapiAccessDenied
	default:
		return mapiCallFailed
	}
}
