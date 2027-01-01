// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/tayga/tms/internal/storage"
)

const (
	ropSyncImportMessage = 0x72
	mapiSyncObjectGone   = 0x80040800
	mapiSyncIgnore       = 0x80040801
	mapiSyncConflict     = 0x80040802
	mapiMaxPCLBytes      = 4096
)

type mapiLineageStore interface {
	MAPISyncObserved(context.Context, string, string, uint64) (storage.MAPISyncObserved, error)
	MAPISyncLineages(context.Context, string, string) (map[string][]byte, error)
}

type mapiImport struct {
	scope     string
	collector uint32
	before    storage.MAPISyncObserved
	lineage   []byte
	conflict  bool
	create    *storage.MAPIReplicaImport
}

type mapiPCL map[[16]byte][]byte

func mapiReadPCL(raw []byte) (mapiPCL, bool) {
	pcl := make(mapiPCL)
	if len(raw) > mapiMaxPCLBytes {
		return nil, false
	}
	r := mapiReader{data: raw}
	for len(r.data) != 0 && !r.bad {
		xid := r.take(int(r.number(1)))
		if !pcl.include(xid) {
			return nil, false
		}
	}
	return pcl, !r.bad
}

func (pcl mapiPCL) include(xid []byte) bool {
	if len(xid) < 17 || len(xid) > 24 {
		return false
	}
	id := [16]byte(xid[:16])
	current := pcl[id]
	if current != nil && len(xid) != len(current) {
		return false
	}
	if bytes.Compare(xid, current) > 0 {
		pcl[id] = xid
	}
	return true
}

func (pcl mapiPCL) contains(xid []byte) bool {
	current := pcl[[16]byte(xid[:16])]
	return len(current) == len(xid) && bytes.Compare(current, xid) >= 0
}

func (pcl mapiPCL) marshal() []byte {
	ids := make([][16]byte, 0, len(pcl))
	for id := range pcl {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b [16]byte) int { return bytes.Compare(a[:], b[:]) })
	var out []byte
	for _, id := range ids {
		xid := pcl[id]
		out = append(append(out, byte(len(xid))), xid...)
	}
	return out
}

// Allow new offline copies in Inbox (including local NDRs), Sent, Deleted
// Items and personal folders. Require a mailbox, a fresh replica key and
// an ownership check at commit. This does not allow editing delivered mail.
func (b *mapiROPBatch) appendFolder(folder mapiFolder) bool {
	if folder.kind != kindMail || folder.shared || folder.mailbox == "" || folder.fid == 0 || b.draftFolder(folder.fid) {
		return false
	}
	return folder.fid == b.tree.special[4] || folder.fid == b.tree.special[6] || folder.fid == b.tree.special[7] ||
		!slices.Contains(b.tree.special[:], folder.fid)
}

func (b *mapiROPBatch) syncImportMessage(ctx context.Context, r *mapiReader, collector uint32, object mapiObject, now time.Time) (response []byte) {
	output, flags, count := int(r.number(1)), byte(r.number(1)), int(r.number(2))
	if trace := traceRequestFromContext(ctx); trace != nil && len(trace.MAPIMessageImports) < 8 {
		defer func() {
			if r.bad || len(response) < 6 {
				return
			}
			role := b.propertyObjectRole(mapiObject{kind: mapiFolderObject, folder: object.folder})
			trace.MAPIMessageImports = append(trace.MAPIMessageImports, fmt.Sprintf("%s:flags=0x%02x:0x%08x",
				role, flags, binary.LittleEndian.Uint32(response[2:6])))
		}()
	}
	if count != 4 {
		r.bad = true
		return nil
	}
	expected := []uint32{fxSourceKey, fxModified, fxChangeKey, fxPredecessor}
	values := make([]mapiDraftValue, len(expected))
	for i, tag := range expected {
		received := uint32(r.number(4))
		if received != tag {
			r.bad = true
			return nil
		}
		values[i] = mapiReadDraftValue(r, uint16(tag), 1252)
	}
	reply := func(code uint32) []byte { return mapiROPResult(ropSyncImportMessage, output, code) }
	if object.kind != mapiSyncObject || !object.sync.collector || object.sync.kind != mapiSyncContents ||
		object.sync.upload.tag != 0 {
		return reply(mapiInvalidObject)
	}
	if flags&^0x50 != 0 {
		return reply(mapiNotSupported)
	}
	key, change := values[0].raw, values[2].raw
	lineage, valid := mapiReadPCL(values[3].raw)
	if r.bad || len(key) != 22 || !valid || !lineage.include(change) {
		return reply(mapiBadROP)
	}
	replica := b.syncReplica()
	if bytes.Equal(change[:16], replica) {
		return reply(mapiBadROP)
	}
	if !bytes.Equal(key[:16], replica) {
		return reply(mapiNotSupported)
	}
	if flags&0x10 != 0 || b.tree.privateContents(object.folder) {
		return b.importAssociated(ctx, output, collector, object, key, change, values[1].raw, lineage, flags&0x10 == 0)
	}
	folder := b.tree.folders[object.folder]
	store, ok := b.store.(mapiLineageStore)
	if !ok {
		return reply(mapiNotSupported)
	}
	if folder.kind == kindMail && (folder.shared || (!b.draftFolder(folder.fid) && !b.appendFolder(folder))) ||
		folder.kind != kindMail && !b.pimWritable(ctx, folder) {
		return reply(mapiAccessDenied)
	}
	scope := mapiSyncScope(mapiSyncContents, folder.fid)
	before, err := store.MAPISyncObserved(ctx, b.user.ID, scope, mapiWireCounter(key[16:]))
	if errors.Is(err, storage.ErrNotFound) {
		return b.syncCreateMessage(ctx, output, collector, object, folder, key, lineage, now)
	}
	if err != nil {
		return reply(mapiCallFailed)
	}
	server, valid := mapiReadPCL(before.Lineage)
	if !valid {
		return reply(mapiCallFailed)
	}
	serverKey := mapiXID(replica, before.Counter)
	if supplied := lineage[[16]byte(replica)]; supplied != nil && (len(supplied) != len(serverKey) || bytes.Compare(supplied, serverKey) > 0) {
		return reply(mapiBadROP)
	}
	if !server.include(serverKey) {
		return reply(mapiCallFailed)
	}
	if server.contains(change) {
		return reply(mapiSyncIgnore)
	}
	// A replay of an already committed import was acknowledged above.
	// Never use the append path to rewrite a delivered message.
	if b.appendFolder(folder) {
		return reply(mapiAccessDenied)
	}
	conflict := false
	for _, xid := range server {
		conflict = conflict || !lineage.contains(xid)
	}
	for _, xid := range server {
		if !lineage.include(xid) {
			return reply(mapiBadROP)
		}
	}
	merged := lineage.marshal()
	if len(merged) > mapiMaxPCLBytes-25 {
		return reply(mapiOutOfMemory)
	}
	entry := mapiObject{logon: object.logon, folder: folder.fid}
	var original *storage.Message
	var pimVersion string
	if folder.kind == kindMail {
		original, err = b.store.GetMessageByID(ctx, before.ID)
		if errors.Is(err, storage.ErrNotFound) || err == nil &&
			(original.MailboxID != folder.mailbox || storage.HasFlag(original.Flags, `\Deleted`)) {
			return reply(mapiSyncObjectGone)
		}
		if err != nil {
			return reply(mapiCallFailed)
		}
		if _, ok := b.loadDraft(original, 1252); !ok {
			return reply(mapiAccessDenied)
		}
		conflict = conflict || storage.MAPIMessageRevision(original) != before.Revision
	} else {
		record := b.loadPIM(ctx, folder, before.ID)
		if record == nil {
			return reply(mapiSyncObjectGone)
		}
		pimVersion = record.version
		conflict = conflict || pimVersion != before.Revision
	}
	id := before.ID
	if conflict {
		if flags&0x40 != 0 {
			return reply(mapiSyncConflict)
		}
		id = uuid.NewSHA1(mapiStoreGUID(b.user, "sync-conflict"), append([]byte(before.ID), change...)).String()
		if b.syncConflictExists(ctx, folder, id) {
			return reply(mapiSyncIgnore)
		}
	}
	entry.imported = &mapiImport{scope: scope, collector: collector, before: before, lineage: merged, conflict: conflict}
	var status uint32
	if original != nil {
		entry.kind = mapiDraftObject
		entry.draft = &mapiDraft{id: id, codePage: 1252, created: original.InternalDate, stored: original}
		if conflict {
			entry.draft.created, entry.draft.stored = now, nil
		}
		status = b.addDraftHandle(output, entry)
	} else {
		entry.kind, entry.pimID = mapiPIMObject, id
		if conflict {
			pimVersion = ""
		}
		entry.pimEdit = &mapiPIMEdit{version: pimVersion}
		status = b.addHandle(output, entry)
	}
	if status != 0 {
		return reply(status)
	}
	return append(reply(0), make([]byte, 8)...)
}

func (b *mapiROPBatch) withSyncImport(ctx context.Context, entry mapiObject) context.Context {
	if entry.imported == nil || entry.imported.conflict {
		return ctx
	}
	receipt := entry.imported
	if receipt.create != nil {
		return storage.WithMAPIReplicaImport(ctx, *receipt.create)
	}
	return storage.WithMAPISyncImport(ctx, b.user.ID, receipt.scope, receipt.before, receipt.lineage)
}

func (b *mapiROPBatch) syncConflictExists(ctx context.Context, folder mapiFolder, id string) bool {
	if folder.kind == kindMail {
		msg, err := b.store.GetMessageByID(ctx, id)
		return err == nil && msg.MailboxID == folder.mailbox
	}
	return b.loadPIM(ctx, folder, id) != nil
}

const mapiConflictPrefix = "Конфликт синхронизации — "

func (b *mapiROPBatch) acknowledgeSyncImport(ctx context.Context, entry mapiObject) {
	receipt := entry.imported
	if receipt == nil || receipt.conflict {
		return
	}
	b.acknowledgeSyncChange(ctx, receipt.collector, receipt.scope, mapiGlobalCounter(b.objectMessageID(entry, receipt.before.ID)))
}

func (b *mapiROPBatch) acknowledgeSyncChange(ctx context.Context, collector uint32, scope string, key uint64) {
	handle, exists := b.handles[collector]
	if !exists || handle.sync == nil || !handle.sync.collector {
		return
	}
	current, err := b.store.(mapiLineageStore).MAPISyncObserved(ctx, b.user.ID, scope, key)
	if err != nil {
		return
	}
	b.acknowledgeSyncCounter(collector, mapiSyncSeen, current.Counter)
}

func (b *mapiROPBatch) acknowledgeSyncCounter(collector, tag uint32, counter uint64) {
	handle, exists := b.handles[collector]
	if !exists || handle.sync == nil || !handle.sync.collector {
		return
	}
	state := *handle.sync
	state.initial = maps.Clone(state.initial)
	if state.initial == nil {
		state.initial = make(mapiSyncState)
	}
	set := append(slices.Clone(state.initial[tag]), mapiIDRange{counter, counter})
	set = mapiNormalizeIDSet(set)
	if len(set) > mapiSyncMaxRanges {
		return
	}
	state.initial[tag] = set
	handle.sync = &state
	b.handles[collector] = handle
}

func (b *mapiROPBatch) syncCreateMessage(ctx context.Context, output int, collector uint32, object mapiObject,
	folder mapiFolder, source []byte, lineage mapiPCL, now time.Time,
) []byte {
	reply := func(code uint32) []byte { return mapiROPResult(ropSyncImportMessage, output, code) }
	if folder.shared {
		return reply(mapiAccessDenied)
	}
	key, status := b.newReplicaKey(ctx, source)
	if status != 0 {
		return reply(status)
	}
	chain := lineage.marshal()
	if len(chain) > mapiMaxPCLBytes-25 {
		return reply(mapiOutOfMemory)
	}
	id := b.nativeReplicaID("message", key)
	scope := mapiSyncScope(mapiSyncContents, folder.fid)
	entry := mapiObject{logon: object.logon, folder: folder.fid, imported: &mapiImport{
		scope: scope, collector: collector, before: storage.MAPISyncObserved{ID: id},
		create: &storage.MAPIReplicaImport{User: b.user.ID, Kind: "message", ID: id, Scope: scope,
			Key: key, Lineage: chain, Read: true},
	}}
	if folder.kind == kindMail {
		if b.mail == nil || (!b.draftFolder(folder.fid) && !b.appendFolder(folder)) {
			return reply(mapiAccessDenied)
		}
		entry.kind = mapiDraftObject
		entry.draft = &mapiDraft{id: id, codePage: 1252, created: now.UTC(), importOnly: b.appendFolder(folder)}
		status = b.addDraftHandle(output, entry)
	} else {
		entry.kind, entry.pimID = mapiPIMObject, id
		entry.pimEdit = &mapiPIMEdit{}
		status = b.addHandle(output, entry)
	}
	if status != 0 {
		return reply(status)
	}
	return append(reply(0), make([]byte, 8)...)
}

func (b *mapiROPBatch) objectMessageID(entry mapiObject, id string) uint64 {
	if entry.imported != nil && entry.imported.create != nil {
		return mapiReplicaID(entry.imported.create.Key)
	}
	return b.messageID(id)
}

func (b *mapiROPBatch) checkReplicaCreate(ctx context.Context, pending *storage.MAPIReplicaImport) uint32 {
	store := b.store.(mapiReplicaStore)
	saved, err := store.MAPIReplicaObject(ctx, b.user.ID, pending.Key)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return 0
	case err != nil:
		return mapiCallFailed
	case saved.Kind == pending.Kind && saved.ID == pending.ID && saved.Active:
		return mapiSyncIgnore
	default:
		return mapiSyncObjectGone
	}
}
