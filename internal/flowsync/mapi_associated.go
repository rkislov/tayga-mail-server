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
	normal    bool // regular contents of a non-IPM folder, not an FAI row
	key       uint64
	modified  time.Time
	changeKey []byte
	importing bool // Only the first SaveChanges of an ICS upload preserves its CK.
	readOnly  bool
	streamErr uint32 // A failed implicit commit invalidates this edit until the message is reopened.
	values    map[uint32][]byte
}

func (a *associatedEdit) size() int {
	n := 0
	for _, v := range a.values {
		n += len(v) + 8
	}
	return n
}
func associatedScope(fid uint64) string { return "fai:" + mapiSyncScope(mapiSyncContents, fid) }

// A regular row in a non-IPM folder is a property bag, not a MIME
// message. Isolate it both from hidden items and the mail sync scope.
func privateContentsScope(fid uint64) string { return "sys:" + mapiSyncScope(mapiSyncContents, fid) }

func (tree *mapiFolderTree) privateContents(fid uint64) bool {
	f := tree.folders[fid]
	if fid == 0 || f.fid != fid || f.kind != kindMail || f.shared || f.mailbox != "" || f.folderType == mapiSearchFolder {
		return false
	}
	switch fid {
	case tree.special[8], tree.special[9], tree.special[11], tree.special[12]: // Common Views, Schedule, Views, Shortcuts
		return true
	}
	// Only privately created generic folders outside the mail hierarchy.
	return f.folderType == mapiGenericFolder && f.parent != 0 && f.parent != tree.special[3] && !slices.Contains(tree.special[:], fid)
}

// A private configuration item is not an envelope. It cannot reach the
// draft writer or SMTP. Allocate its MID only when a validated Save commits.
func (b *mapiROPBatch) createPropertyItem(ctx context.Context, output int, logon byte, fid uint64, normal bool) []byte {
	folder, ok := b.tree.folders[fid]
	if !ok || folder.shared || !b.folderAllowed(ctx, folder) {
		return mapiROPResult(ropCreateMessage, output, mapiAccessDenied)
	}
	if _, ok := b.store.(associatedStore); !ok {
		return mapiROPResult(ropCreateMessage, output, mapiNotSupported)
	}
	if _, ok := b.store.(mapiReplicaStore); !ok {
		return mapiROPResult(ropCreateMessage, output, mapiNotSupported)
	}
	scope := associatedScope(fid)
	if normal {
		if !b.tree.privateContents(fid) {
			return mapiROPResult(ropCreateMessage, output, mapiAccessDenied)
		}
		scope = privateContentsScope(fid)
	}
	obj := mapiObject{kind: mapiAssociatedObject, logon: logon, folder: fid,
		associated: &associatedEdit{normal: normal, values: make(map[uint32][]byte)},
		imported:   &mapiImport{scope: scope, lineage: []byte{}},
	}
	status := b.addHandle(output, obj)
	out := mapiROPResult(ropCreateMessage, output, status)
	if status == 0 {
		out = append(out, 0)
	}
	return out
}

func (b *mapiROPBatch) importAssociated(ctx context.Context, output int, collector uint32, parent mapiObject, source, change, timestamp []byte, lineage mapiPCL, normal bool) []byte {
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
	if normal {
		scope = privateContentsScope(parent.folder)
	}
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
	modified := mapiReadFileTime(timestamp)
	if modified == nil || !bytes.Equal(lineage[[16]byte(change[:16])], change) {
		return reply(mapiBadROP)
	}
	edit := &associatedEdit{normal: normal, key: key, values: map[uint32][]byte{}, changeKey: bytes.Clone(change), modified: *modified, importing: true}
	if len(local) == 0 {
		if code := b.checkAssociatedHistory(lineage, nil, 0); code != 0 {
			return reply(code)
		}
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
		existing, ok := b.decodeAssociated(current, normal)
		if !ok {
			return reply(mapiCallFailed)
		}
		serverKey := mapiCurrentChange(b.syncReplica(), current.Counter, existing.changeKey)
		if !seen.include(serverKey) {
			return reply(mapiCallFailed)
		}
		if code := b.checkAssociatedHistory(lineage, seen, current.Counter); code != 0 {
			return reply(code)
		}
		// An ICS import replaces all properties (MS-OXCFXICS 3.3.5.8.7).
		// Partial edits enter through OpenMessage instead.
		receipt.before = storage.MAPISyncObserved{ID: id, Counter: current.Counter}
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

// Private rows have per-user, per-folder, per-table scopes. They must never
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
	normal := false
	if len(rows) == 0 && b.tree.privateContents(folder.fid) {
		normal = true
		rows, err = db.MAPIAssociatedItems(ctx, b.user.ID, privateContentsScope(folder.fid), key)
		if err != nil {
			return reply(mapiCallFailed)
		}
	}
	if len(rows) != 1 {
		return reply(mapiNotFound)
	}
	obj, ok := b.associatedObject(folder.fid, logon, rows[0], flags&1 == 0, normal)
	if !ok {
		return reply(mapiCallFailed)
	}
	if obj.associated.size()+b.draftMemory(0) > mapiMaxDraftBytes {
		return reply(mapiOutOfMemory)
	}
	if status := b.addHandle(output, obj); status != 0 {
		return reply(status)
	}
	return obj.associated.appendMessageInfo(reply(0))
}

func (b *mapiROPBatch) associatedObject(fid uint64, logon byte, row storage.MAPIAssociated, readOnly, normal bool) (mapiObject, bool) {
	edit, ok := b.decodeAssociated(row, normal)
	if !ok {
		return mapiObject{}, false
	}
	// A locally created item has no remote predecessor. SQLite can
	// return a nil slice for an empty BLOB; the stored lineage is NOT NULL.
	if row.Lineage == nil {
		row.Lineage = []byte{}
	}
	edit.readOnly = readOnly
	scope := associatedScope(fid)
	if normal {
		scope = privateContentsScope(fid)
	}
	receipt := &mapiImport{scope: scope, lineage: row.Lineage, before: storage.MAPISyncObserved{
		ID: b.nativeReplicaID("associated", row.Key), Counter: row.Counter,
	}}
	return mapiObject{kind: mapiAssociatedObject, logon: logon, folder: fid, associated: edit, imported: receipt}, true
}

// Enumeration and OpenMessage use the same per-owner, per-table scope.
// No fallback to ordinary mail if a folder has no associated contents.
func (b *mapiROPBatch) associatedRows(ctx context.Context, table mapiObject) ([]mapiObject, bool) {
	folder, ok := b.tree.folders[table.folder]
	if !ok || folder.shared || !b.folderAllowed(ctx, folder) {
		return nil, false
	}
	db, ok := b.store.(associatedStore)
	if !ok {
		return nil, false
	}
	scope := associatedScope(folder.fid)
	if !table.faiTable {
		if !b.tree.privateContents(folder.fid) {
			return nil, false
		}
		scope = privateContentsScope(folder.fid)
	}
	items, err := db.MAPIAssociatedItems(ctx, b.user.ID, scope, 0)
	if err != nil {
		return nil, false
	}
	var settings inboxSettings
	if table.faiTable {
		settings = b.inboxSettings(folder.fid, items)
	}
	rows := make([]mapiObject, 0, len(items)-settings.count)
	for _, item := range items {
		if settings.redundant.has(item.Key) {
			continue
		}
		obj, ok := b.associatedObject(folder.fid, table.logon, item, true, !table.faiTable)
		if !ok {
			return nil, false
		}
		rows = append(rows, obj)
	}
	return rows, true
}

func (a *associatedEdit) property(tag uint32) []byte {
	if raw, ok := a.values[tag]; ok {
		return raw
	}
	// Outlook reads this optional binary value next to CK, PCL, last
	// modification time and class when reconciling these FAI objects.
	// Represent an absent payload as a zero-length binary, only on read.
	// Never persist it or synthesise replica/change identifiers.
	if tag == 0x0e0b0102 {
		class := a.property(0x001a001f)
		if bytes.Equal(class, mapiUnicode(nil, listSettingsClass)) ||
			bytes.Equal(class, mapiUnicode(nil, "IPM.ExtendedRule.Message")) {
			return mapiBinaryProperty(nil)
		}
	}
	if uint16(tag) == 0x001e || uint16(tag) == 0x001f {
		if raw, ok := a.values[tag^1]; ok {
			var send byte
			if uint16(tag) == 0x001f {
				send = 8
			}
			if _, value, valid := mapiCopyStrings(tag^1, raw, send); valid {
				return value
			}
		}
	}
	return nil
}

func associatedWritableTag(tag uint32) bool {
	// Source identity, lineage, change numbers and visibility are server-owned.
	if tag>>16 >= 0x4000 && tag>>16 < 0x4100 {
		return false
	}
	switch tag >> 16 {
	case 0x6748, 0x0fff, 0x0e09, 0x0ff6, 0x65e0, 0x65e1, 0x65e2, 0x65e3, 0x674a, 0x67a4, 0x67aa, 0x3008, 0x0e08:
		return false
	}
	return true
}

func (b *mapiROPBatch) setAssociated(r *mapiReader, handle uint32, index int, o mapiObject) []byte {
	block := mapiReader{data: r.take(int(r.number(2)))}
	if o.associated.readOnly || b.pendingSaves[o.imported] != nil {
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
		if !associatedWritableTag(tag) {
			continue
		}
		if uint16(tag) == 0x001e || uint16(tag) == 0x001f {
			delete(next.values, tag^1) // One value per string property, regardless of wire encoding.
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

// CommitStream updates the private edit only. SaveChangesMessage persists it.
func (b *mapiROPBatch) commitAssociatedStream(handle uint32, current *associatedEdit, tag uint32, data []byte) (*associatedEdit, uint32) {
	next := *current
	next.values = maps.Clone(current.values)
	if uint16(tag) == 0x0102 {
		if len(data) > 65535 {
			return nil, mapiOutOfMemory
		}
		next.values[tag] = mapiBinaryProperty(data)
	} else {
		width := 1
		if uint16(tag) == 0x001f {
			width = 2
		}
		if len(data)%width != 0 {
			return nil, mapiBadROP
		}
		terminator := make([]byte, width)
		if !bytes.HasSuffix(data, terminator) {
			data = append(bytes.Clone(data), terminator...)
		}
		r := mapiReader{data: data}
		mapiDraftString(&r, width == 2, 1252)
		if r.bad || len(r.data) != 0 {
			return nil, mapiBadROP
		}
		delete(next.values, tag^1)
		next.values[tag] = data
	}
	if len(next.values) > mapiMaxColumns || next.size() > 768<<10 || next.size()+b.draftMemory(handle) > mapiMaxDraftBytes {
		return nil, mapiOutOfMemory
	}
	return &next, 0
}

type mapiSaveResult struct {
	changeKey []byte
	key       uint64
	modified  time.Time
	counter   uint64
	status    uint32
}

func (b *mapiROPBatch) saveAssociated(index, input int, handle uint32, o mapiObject, readOnly bool) []byte {
	a := o.associated
	if a.streamErr != 0 {
		return mapiROPResult(ropSaveChangesMessage, index, a.streamErr)
	}
	if a.readOnly || o.imported == nil || b.pendingSaves[o.imported] != nil || b.hasUncommittedDraftStream(handle) {
		return mapiROPResult(ropSaveChangesMessage, index, mapiAccessDenied)
	}
	if b.pendingSaves == nil {
		b.pendingSaves = make(map[*mapiImport]*mapiSaveResult)
	}
	saved := &mapiSaveResult{key: a.key, modified: time.Now().Truncate(time.Millisecond)}
	if a.importing {
		saved.changeKey, saved.modified = a.changeKey, a.modified
	}
	b.pendingSaves[o.imported] = saved
	answer := binary.LittleEndian.AppendUint64(append(mapiROPResult(ropSaveChangesMessage, index, 0), byte(input)), 0)
	b.effects = append(b.effects, mapiWriteEffect{answer: answer, apply: func(ctx context.Context) (status uint32) {
		defer func() { saved.status = status }()
		db := b.store.(associatedStore)
		raw, err := json.Marshal(a.values)
		if err != nil || len(raw) > 1<<20 {
			return mapiOutOfMemory
		}
		lock := b.syncLock()
		lock.Lock()
		defer lock.Unlock()
		receipt := *o.imported
		if saved.key == 0 {
			saved.key, err = b.store.(mapiReplicaStore).ReserveMAPIReplicaIDs(ctx, b.user.ID, 1)
			if err != nil {
				return mapiCallFailed
			}
			receipt.before.ID = b.nativeReplicaID("associated", saved.key)
			receipt.create = &storage.MAPIReplicaImport{User: b.user.ID, Kind: "associated", ID: receipt.before.ID, Scope: receipt.scope, Key: saved.key, Read: true, Lineage: receipt.lineage}
		}
		record := storage.MAPIAssociated{Key: saved.key, Counter: receipt.before.Counter, Values: raw, Modified: saved.modified.UnixMilli()}
		if a.importing {
			record.ImportedVersion = append(mapiFileTime(a.modified), a.changeKey...)
		}
		saved.counter, err = db.SaveMAPIAssociated(b.withSyncImport(ctx, mapiObject{imported: &receipt}), b.user.ID, receipt.scope, receipt.before.ID, record)
		if errors.Is(err, storage.ErrMessageChanged) {
			return mapiSyncConflict
		}
		if err != nil {
			return mapiCallFailed
		}
		binary.LittleEndian.PutUint64(answer[7:], mapiReplicaID(saved.key))
		tag := uint32(mapiSyncSeenFAI)
		if a.normal {
			tag = mapiSyncSeen
		}
		b.acknowledgeSyncCounter(o.imported.collector, tag, saved.counter)
		if current, ok := b.handles[handle]; ok && current.imported == o.imported {
			next := *a
			next.key = saved.key
			next.readOnly = readOnly
			next.modified = saved.modified
			next.changeKey, next.importing = saved.changeKey, false
			receipt.before.Counter, receipt.create = saved.counter, nil
			current.associated, current.imported = &next, &receipt
			b.handles[handle] = current
		}
		return 0
	}})
	return answer
}

// Private metadata can carry an explicit PidTagMessageDeliveryTime.
// For ordinary mail, modified already contains the mailbox delivery date.
func (item *mapiSyncItem) deliveryTime() time.Time {
	if raw := item.associated[0x0e060040]; len(raw) == 8 {
		if delivered := mapiReadFileTime(raw); delivered != nil {
			return *delivered
		}
	}
	return item.modified
}

func (b *mapiROPBatch) mergeAssociated(ctx context.Context, folder mapiFolder, s *mapiSyncContext, final *mapiSyncSnapshot) uint32 {
	if !folder.shared {
		if b.tree.privateContents(folder.fid) {
			if code := b.mergePropertyItems(ctx, folder, s, final, true); code != 0 {
				return code
			}
		}
		if code := b.mergePropertyItems(ctx, folder, s, final, false); code != 0 {
			return code
		}
	}
	// MS-OXCFXICS 3.2.5.9.1.1 orders the combined download, including FAI.
	if s.extra&mapiSyncDelivery != 0 {
		slices.SortStableFunc(final.changes, func(a, b mapiSyncItem) int { return b.deliveryTime().Compare(a.deliveryTime()) })
	}
	return 0
}

func (b *mapiROPBatch) mergePropertyItems(ctx context.Context, folder mapiFolder, s *mapiSyncContext, final *mapiSyncSnapshot, normal bool) uint32 {
	db, ok := b.store.(associatedStore)
	if !ok {
		return mapiNotSupported
	}
	scope, flag, tag := associatedScope(folder.fid), uint16(mapiSyncAssociated), uint32(mapiSyncSeenFAI)
	if normal {
		scope, flag, tag = privateContentsScope(folder.fid), mapiSyncNormal, mapiSyncSeen
	}
	rows, err := db.MAPIAssociatedItems(ctx, b.user.ID, scope, 0)
	if err != nil {
		return mapiCallFailed
	}
	ids := slices.Clone(final.state[mapiSyncGiven])
	seen := slices.Clone(s.initial[tag])
	var protected mapiIDSet
	var settings inboxSettings
	var retired mapiIDSet
	if !normal && !s.explicitMIDs && s.flags&flag != 0 {
		settings = b.inboxSettings(folder.fid, rows)
	}
	for _, row := range rows {
		id := mapiIDRange{row.Key, row.Key}
		// All these objects still exist. A combined mail/FAI pass may
		// have provisionally classified them as deleted.
		protected = append(protected, id)
		if settings.redundant.has(row.Key) {
			// MS-OXCFXICS 2.2.4.3.3: only report previously given MIDs.
			// Keep them in the checkpoint if notifications are suppressed.
			if s.initial[mapiSyncGiven].has(row.Key) {
				if s.flags&(mapiSyncNoDelete|mapiSyncIgnoreScope) == 0 {
					retired = append(retired, id)
				} else {
					ids = append(ids, id)
				}
			}
			continue
		}
		if s.flags&flag == 0 {
			if s.initial[mapiSyncGiven].has(row.Key) {
				ids = append(ids, id)
			}
			continue
		}
		ids = append(ids, id)
		seen = append(seen, mapiIDRange{row.Counter, row.Counter})
		if s.initial[mapiSyncGiven].has(row.Key) && s.initial[tag].has(row.Counter) {
			continue
		}
		edit, ok := b.decodeAssociated(row, normal)
		if !ok {
			return mapiCallFailed
		}
		final.changes = append(final.changes, mapiSyncItem{folder: folder, objectID: mapiReplicaID(row.Key), change: row.Counter, lineage: row.Lineage, modified: edit.modified, changeKey: edit.changeKey, associated: edit.values, normalMetadata: normal})
	}
	final.deleted = final.deleted.minus(mapiNormalizeIDSet(protected))
	final.state[mapiSyncGiven] = mapiNormalizeIDSet(ids)
	if settings.count > 0 {
		if trace := traceRequestFromContext(ctx); trace != nil {
			trace.MAPISettingsDuplicates = settings.count
			trace.MAPISettingsRetired = len(retired)
		}
		if len(retired) != 0 {
			final.outOfScope = mapiNormalizeIDSet(retired)
			final.state[mapiSyncGiven] = final.state[mapiSyncGiven].minus(final.outOfScope)
		}
	}
	final.state[tag] = mapiNormalizeIDSet(seen)
	if len(final.outOfScope) > mapiSyncMaxRanges || len(final.deleted) > mapiSyncMaxRanges || len(final.state[tag]) > mapiSyncMaxRanges || len(final.state[mapiSyncGiven]) > mapiSyncMaxRanges {
		return mapiOutOfMemory
	}
	return 0
}
