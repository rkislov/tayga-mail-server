// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/tayga/tms/internal/storage"
)

const (
	mapiSyncAssociated = 0x0010
	ropReloadCached    = 0x10
)

type associatedStore interface {
	MAPIAssociatedItems(context.Context, string, string, uint64) ([]storage.MAPIAssociated, error)
	SaveMAPIAssociated(context.Context, string, string, string, storage.MAPIAssociated) (uint64, error)
}
type associatedEdit struct {
	key      uint64
	modified time.Time
	readOnly bool
	values   map[uint32][]byte
}

func (a *associatedEdit) size() int {
	n := 0
	for _, v := range a.values {
		n += len(v) + 8
	}
	return n
}
func associatedScope(fid uint64) string { return "fai:" + mapiSyncScope(mapiSyncContents, fid) }

func (b *mapiROPBatch) importAssociated(ctx context.Context, output int, collector uint32, parent mapiObject, source, change []byte, lineage mapiPCL) []byte {
	reply := func(code uint32) []byte { return mapiROPResult(ropSyncImportMessage, output, code) }
	folder, ok := b.tree.folders[parent.folder]
	if !ok || folder.shared {
		return reply(mapiAccessDenied)
	}
	db, ok := b.store.(associatedStore)
	if !ok {
		return reply(mapiNotSupported)
	}
	scope := associatedScope(parent.folder)
	key := mapiWireCounter(source[16:])
	if key == 0 {
		return reply(mapiBadROP)
	}
	local, err := db.MAPIAssociatedItems(ctx, b.user.ID, scope, key)
	if err != nil {
		return reply(mapiCallFailed)
	}
	receipt := &mapiImport{collector: collector, scope: scope}
	id := b.nativeReplicaID("associated", key)
	edit := &associatedEdit{key: key, values: map[uint32][]byte{}}
	if len(local) == 0 {
		if _, code := b.newReplicaKey(ctx, source); code != 0 {
			return reply(code)
		}
		receipt.before.ID = id
		receipt.create = &storage.MAPIReplicaImport{User: b.user.ID, Kind: "associated", ID: id, Scope: scope, Key: key, Read: true, Lineage: lineage.marshal()}
	} else {
		current := local[0]
		seen, ok := mapiReadPCL(current.Lineage)
		if !ok {
			return reply(mapiCallFailed)
		}
		if seen.contains(change) {
			return reply(mapiSyncIgnore)
		}
		serverKey := mapiXID(b.syncReplica(), current.Counter)
		if !lineage.contains(serverKey) {
			return reply(mapiSyncConflict)
		}
		for _, xid := range seen {
			if !lineage.include(xid) {
				return reply(mapiBadROP)
			}
		}
		receipt.before = storage.MAPISyncObserved{ID: id, Counter: current.Counter}
		if json.Unmarshal(current.Values, &edit.values) != nil || edit.values == nil {
			return reply(mapiCallFailed)
		}
	}
	receipt.lineage = lineage.marshal()
	if len(receipt.lineage) > mapiMaxPCLBytes-25 || edit.size()+b.draftMemory(0) > mapiMaxDraftBytes {
		return reply(mapiOutOfMemory)
	}
	entry := mapiObject{logon: parent.logon, folder: parent.folder, kind: mapiAssociatedObject, associated: edit, imported: receipt}
	if status := b.addHandle(output, entry); status != 0 {
		return reply(status)
	}
	return append(reply(0), make([]byte, 8)...)
}

// Private views have their own per-user, per-folder scope. They must never
// enter the ordinary mail or PIM message cache.
func (b *mapiROPBatch) openAssociated(ctx context.Context, output int, logon byte, folder mapiFolder, key, flags uint64) []byte {
	reply := func(code uint32) []byte { return mapiROPResult(ropOpenMessage, output, code) }
	db, ok := b.store.(associatedStore)
	if !ok || folder.shared || key == 0 {
		return reply(mapiNotFound)
	}
	scope := associatedScope(folder.fid)
	rows, err := db.MAPIAssociatedItems(ctx, b.user.ID, scope, key)
	if err != nil {
		return reply(mapiCallFailed)
	}
	if len(rows) != 1 {
		return reply(mapiNotFound)
	}
	row := rows[0]
	edit := &associatedEdit{key: key, modified: time.UnixMilli(row.Modified), readOnly: flags&1 == 0}
	if json.Unmarshal(row.Values, &edit.values) != nil || edit.values == nil || row.Counter == 0 {
		return reply(mapiCallFailed)
	}
	if edit.size()+b.draftMemory(0) > mapiMaxDraftBytes {
		return reply(mapiOutOfMemory)
	}
	receipt := &mapiImport{scope: scope, lineage: row.Lineage, before: storage.MAPISyncObserved{
		ID: b.nativeReplicaID("associated", key), Counter: row.Counter,
	}}
	obj := mapiObject{kind: mapiAssociatedObject, logon: logon, folder: folder.fid, associated: edit, imported: receipt}
	if status := b.addHandle(output, obj); status != 0 {
		return reply(status)
	}
	// Empty subject prefix, normalized subject and recipient table.
	return append(reply(0), 0, 1, 1, 0, 0, 0, 0, 0)
}

func (b *mapiROPBatch) setAssociated(r *mapiReader, handle uint32, index int, o mapiObject) []byte {
	block := mapiReader{data: r.take(int(r.number(2)))}
	if o.associated.readOnly || b.viewSaves[o.imported] != nil {
		return mapiROPResult(ropSetProperties, index, mapiAccessDenied)
	}
	count := int(block.number(2))
	if count > mapiMaxColumns || count > len(block.data)/4 {
		return mapiROPResult(ropSetProperties, index, mapiBadROP)
	}
	next := *o.associated
	next.values = maps.Clone(next.values)
	for i := 0; i < count; i++ {
		tag := uint32(block.number(4))
		before := block.data
		mapiReadDraftValue(&block, uint16(tag), 1252)
		if block.bad {
			return mapiROPResult(ropSetProperties, index, mapiNotSupported)
		}
		// Source identity, lineage, change numbers and visibility are server-owned.
		if tag>>16 >= 0x4000 && tag>>16 < 0x4100 {
			continue
		}
		switch tag >> 16 {
		case 0x65e0, 0x65e1, 0x65e2, 0x65e3, 0x674a, 0x67a4, 0x67aa, 0x3008, 0x0e08:
			continue
		}
		next.values[tag] = bytes.Clone(before[:len(before)-len(block.data)])
	}
	if block.bad || len(block.data) != 0 {
		return mapiROPResult(ropSetProperties, index, mapiBadROP)
	}
	if len(next.values) > mapiMaxColumns || next.size() > 768<<10 || next.size()+b.draftMemory(handle) > mapiMaxDraftBytes {
		return mapiROPResult(ropSetProperties, index, mapiOutOfMemory)
	}
	o.associated = &next
	b.handles[handle] = o
	return append(mapiROPResult(ropSetProperties, index, 0), 0, 0)
}

type associatedSave struct {
	modified time.Time
	counter  uint64
	status   uint32
}

func (b *mapiROPBatch) saveAssociated(index, input int, handle uint32, o mapiObject, readOnly bool) []byte {
	a := o.associated
	if a.readOnly || o.imported == nil || b.viewSaves[o.imported] != nil {
		return mapiROPResult(ropSaveChangesMessage, index, mapiAccessDenied)
	}
	if b.viewSaves == nil {
		b.viewSaves = make(map[*mapiImport]*associatedSave)
	}
	saved := &associatedSave{modified: time.Now().Truncate(time.Millisecond)}
	b.viewSaves[o.imported] = saved
	b.effects = append(b.effects, mapiWriteEffect{apply: func(ctx context.Context) (status uint32) {
		defer func() { saved.status = status }()
		db := b.store.(associatedStore)
		raw, err := json.Marshal(a.values)
		if err != nil || len(raw) > 1<<20 {
			return mapiOutOfMemory
		}
		lock := b.syncLock()
		lock.Lock()
		defer lock.Unlock()
		record := storage.MAPIAssociated{Key: a.key, Counter: o.imported.before.Counter, Values: raw, Modified: saved.modified.UnixMilli()}
		saved.counter, err = db.SaveMAPIAssociated(b.withSyncImport(ctx, o), b.user.ID, o.imported.scope, o.imported.before.ID, record)
		if errors.Is(err, storage.ErrMessageChanged) {
			return mapiSyncConflict
		}
		if err != nil {
			return mapiCallFailed
		}
		b.acknowledgeSyncCounter(o.imported.collector, mapiSyncSeenFAI, saved.counter)
		if current, ok := b.handles[handle]; ok && current.imported == o.imported {
			next, receipt := *a, *o.imported
			next.readOnly = readOnly
			next.modified = time.UnixMilli(record.Modified)
			receipt.before.Counter, receipt.create = saved.counter, nil
			current.associated, current.imported = &next, &receipt
			b.handles[handle] = current
		}
		return 0
	}})
	return binary.LittleEndian.AppendUint64(append(mapiROPResult(ropSaveChangesMessage, index, 0), byte(input)), mapiReplicaID(a.key))
}

func (b *mapiROPBatch) mergeAssociated(ctx context.Context, folder mapiFolder, s *mapiSyncContext, final *mapiSyncSnapshot) uint32 {
	if folder.shared {
		return 0
	}
	db, ok := b.store.(associatedStore)
	if !ok {
		return mapiNotSupported
	}
	rows, err := db.MAPIAssociatedItems(ctx, b.user.ID, associatedScope(folder.fid), 0)
	if err != nil {
		return mapiCallFailed
	}
	ids := slices.Clone(final.state[mapiSyncGiven])
	seen := slices.Clone(s.initial[mapiSyncSeenFAI])
	var protected mapiIDSet
	for _, row := range rows {
		id := mapiIDRange{row.Key, row.Key}
		protected = append(protected, id)
		if s.flags&mapiSyncAssociated == 0 {
			if s.initial[mapiSyncGiven].has(row.Key) {
				ids = append(ids, id)
			}
			continue
		}
		ids = append(ids, id)
		seen = append(seen, mapiIDRange{row.Counter, row.Counter})
		if s.initial[mapiSyncGiven].has(row.Key) && s.initial[mapiSyncSeenFAI].has(row.Counter) {
			continue
		}
		var props map[uint32][]byte
		if json.Unmarshal(row.Values, &props) != nil || props == nil {
			return mapiCallFailed
		}
		final.changes = append(final.changes, mapiSyncItem{folder: folder, objectID: mapiReplicaID(row.Key), change: row.Counter, lineage: row.Lineage, modified: time.UnixMilli(row.Modified), associated: props})
	}
	final.deleted = final.deleted.minus(mapiNormalizeIDSet(protected))
	final.state[mapiSyncGiven] = mapiNormalizeIDSet(ids)
	final.state[mapiSyncSeenFAI] = mapiNormalizeIDSet(seen)
	if len(final.state[mapiSyncSeenFAI]) > mapiSyncMaxRanges || len(final.state[mapiSyncGiven]) > mapiSyncMaxRanges {
		return mapiOutOfMemory
	}
	return 0
}
