// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"sync"
	"time"

	"github.com/tayga/tms/internal/storage"
)

const (
	ropFastTransferCopyTo    = 0x4d
	ropFastTransferGetBuffer = 0x4e
	ropSyncConfigure         = 0x70
	ropSyncStateBegin        = 0x75
	ropSyncStateContinue     = 0x76
	ropSyncStateEnd          = 0x77
	ropSyncGetTransferState  = 0x82

	mapiSyncContents    = 1
	mapiSyncHierarchy   = 2
	mapiSyncUnicode     = 0x0001
	mapiSyncNoDelete    = 0x0002
	mapiSyncIgnoreScope = 0x0004
	mapiSyncRead        = 0x0008
	mapiSyncNormal      = 0x0020
	mapiSyncOnly        = 0x0080
	mapiSyncNoForeign   = 0x0100
	mapiSyncReserved    = 0x1000
	mapiSyncIgnoreOnFAI = 0x4000
	mapiSyncEID         = 1
	mapiSyncSize        = 2
	mapiSyncCN          = 4
	mapiSyncDelivery    = 8

	mapiSyncGiven       = 0x40170003
	mapiSyncSeen        = 0x67960102
	mapiSyncSeenFAI     = 0x67da0102
	mapiSyncSeenRead    = 0x67d20102
	mapiSyncMaxState    = 512 << 10
	mapiSyncMaxRanges   = 32768
	mapiSyncMaxObjects  = 20000
	maxMAPIFastFragment = 32 << 20
)

type mapiSyncState map[uint32]mapiIDSet

type mapiSyncUpload struct {
	tag   uint32
	size  int
	chunk []byte
}

type mapiSyncContext struct {
	kind         byte
	flags        uint16
	send         byte
	extra        uint32
	tags         []uint32
	initial      mapiSyncState
	upload       mapiSyncUpload
	snapshot     *mapiSyncSnapshot
	explicitMIDs bool // CopyMessages by MID must still resolve hidden placeholders.
	stateOnly    bool
	collector    bool
	next         int
	total        int
	fragment     mapiFastFragment
	fragmentPos  int
	done         bool
}

type mapiSyncItem struct {
	changeKey      []byte // Foreign CK for an imported property item, distinct from change (local CN).
	associated     map[uint32][]byte
	normalMetadata bool
	id, revision   string
	objectID       uint64
	folder         mapiFolder
	message        *storage.Message
	pim            *mapiPIMRecord
	modified       time.Time
	childFolders   bool
	inScope        bool
	read           bool
	change         uint64
	lineage        []byte
}

type mapiSyncSnapshot struct {
	changes                           []mapiSyncItem
	sharedFolders                     []mapiFolder
	state                             mapiSyncState
	deleted, outOfScope, read, unread mapiIDSet
}

type mapiRevisionStore interface {
	ObserveMAPIRevisions(context.Context, string, string, []storage.MAPIRevision) (map[string]storage.MAPIChangeNumbers, error)
}

// Serialize sampling and persistence together so two MAPI sessions cannot
// apply snapshots of the same mailbox out of order.
var mapiSyncLocks [64]sync.Mutex

func (b *mapiROPBatch) syncLock() *sync.Mutex {
	return &mapiSyncLocks[b.syncReplica()[0]%byte(len(mapiSyncLocks))]
}

func (b *mapiROPBatch) configureSync(r *mapiReader, object mapiObject) []byte {
	output := int(r.number(1))
	kind, send, flags := byte(r.number(1)), byte(r.number(1)), uint16(r.number(2))
	restriction := r.take(int(r.number(2)))
	extra := uint32(r.number(4))
	tags := mapiReadTags(r, int(r.number(2)))
	switch {
	case object.kind != mapiFolderObject:
		return mapiROPResult(ropSyncConfigure, output, mapiInvalidObject)
	case flags&mapiSyncReserved != 0:
		return mapiROPResult(ropSyncConfigure, output, mapiInvalidParameter)
	case len(restriction) != 0:
		return mapiROPResult(ropSyncConfigure, output, mapiNotSupported)
	case kind != mapiSyncContents && kind != mapiSyncHierarchy, r.bad, send&1 != byte(flags&1):
		return mapiROPResult(ropSyncConfigure, output, mapiBadROP)
	}
	s := &mapiSyncContext{kind: kind, flags: flags, send: send, extra: extra, tags: tags}
	return mapiROPResult(ropSyncConfigure, output, b.addSyncHandle(output, object, s))
}

func (b *mapiROPBatch) uploadSyncState(r *mapiReader, op byte, handle uint32, index int, object mapiObject) []byte {
	var tag uint32
	var size int
	var data []byte
	switch op {
	case ropSyncStateBegin:
		tag, size = uint32(r.number(4)), int(r.number(4))
		if tag == 0x40170102 {
			tag = mapiSyncGiven
		}
	case ropSyncStateContinue:
		data = r.take(int(r.number(4)))
	}
	if object.kind != mapiSyncObject || object.sync.stateOnly || object.sync.snapshot != nil {
		return mapiROPResult(op, index, mapiInvalidObject)
	}
	s := *object.sync
	u := s.upload
	switch op {
	case ropSyncStateBegin:
		if u.tag != 0 || size < 0 || size > mapiSyncMaxState || tag != mapiSyncGiven && tag != mapiSyncSeen &&
			tag != mapiSyncSeenFAI && tag != mapiSyncSeenRead {
			return mapiROPResult(op, index, mapiBadROP)
		}
		s.upload = mapiSyncUpload{tag: tag, size: size}
	case ropSyncStateContinue:
		if u.tag == 0 || len(data) > u.size-len(u.chunk) {
			return mapiROPResult(op, index, mapiBadROP)
		}
		s.upload.chunk = append(bytes.Clone(u.chunk), data...)
	case ropSyncStateEnd:
		if u.tag == 0 || len(u.chunk) != u.size {
			return mapiROPResult(op, index, mapiBadROP)
		}
		set, ok := mapiDecodeIDSet(u.chunk, b.syncReplica())
		if !ok {
			return mapiROPResult(op, index, mapiBadROP)
		}
		initial := make(mapiSyncState, len(s.initial)+1)
		for key, existing := range s.initial {
			initial[key] = existing
		}
		if !s.collector || u.tag != mapiSyncGiven {
			initial[u.tag] = set
		}
		s.initial, s.upload = initial, mapiSyncUpload{}
	}
	object.sync = &s
	b.handles[handle] = object
	return mapiROPResult(op, index, 0)
}

func (b *mapiROPBatch) syncTransferState(r *mapiReader, object mapiObject) []byte {
	output := int(r.number(1))
	if object.kind != mapiSyncObject || object.sync.stateOnly || object.sync.upload.tag != 0 {
		return mapiROPResult(ropSyncGetTransferState, output, mapiInvalidObject)
	}
	state := object.sync.initial
	var shares []mapiFolder
	if object.sync.done {
		state = object.sync.snapshot.state
		shares = object.sync.snapshot.sharedFolders
	}
	s := &mapiSyncContext{kind: object.sync.kind, flags: object.sync.flags, total: 1, stateOnly: true, snapshot: &mapiSyncSnapshot{state: state, sharedFolders: shares}}
	return mapiROPResult(ropSyncGetTransferState, output, b.addSyncHandle(output, object, s))
}

func (b *mapiROPBatch) addSyncHandle(output int, parent mapiObject, s *mapiSyncContext) uint32 {
	count := 0
	for _, object := range b.handles {
		if object.kind == mapiSyncObject {
			count++
		}
	}
	if count >= 64 {
		return mapiOutOfMemory
	}
	return b.addHandle(output, mapiObject{kind: mapiSyncObject, logon: parent.logon, folder: parent.folder, sync: s})
}

func (b *mapiROPBatch) syncReplica() []byte {
	return mapiGUID(nil, mapiStoreGUID(b.user, "replica"))
}

func (b *mapiROPBatch) getSyncSnapshot(ctx context.Context, fid uint64, s *mapiSyncContext) (*mapiSyncSnapshot, uint32) {
	store, ok := b.store.(mapiRevisionStore)
	if !ok {
		return nil, mapiNotSupported
	}
	lock := b.syncLock()
	lock.Lock()
	defer lock.Unlock()
	tree, err := loadMAPIFolders(ctx, b.store, b.user)
	if err != nil {
		return nil, mapiCallFailed
	}
	folder, exists := tree.folders[fid]
	if !exists {
		return nil, mapiNotFound
	}
	b.tree = tree
	if s.kind == mapiSyncContents && s.flags&mapiSyncNormal == 0 {
		final := &mapiSyncSnapshot{state: make(mapiSyncState)}
		for key, val := range s.initial {
			final.state[key] = val
		}
		if s.flags&mapiSyncAssociated != 0 {
			return final, b.mergeAssociated(ctx, folder, s, final)
		}
		return final, 0
	}
	items, status := b.syncItems(ctx, folder, s)
	if status != 0 {
		return nil, status
	}
	revisions := make([]storage.MAPIRevision, 0, len(items))
	for _, item := range items {
		revisions = append(revisions, storage.MAPIRevision{ID: item.id, Revision: item.revision, ObjectKey: mapiGlobalCounter(item.objectID), Read: item.read})
	}
	scope := fid
	if s.kind == mapiSyncHierarchy {
		// Different hierarchy views can contain the same folder. It must
		// keep the same change key in each view until the folder changes.
		scope = tree.special[0]
	}
	versions, err := store.ObserveMAPIRevisions(ctx, b.user.ID, mapiSyncScope(s.kind, scope), revisions)
	if err != nil {
		return nil, mapiCallFailed
	}
	final := &mapiSyncSnapshot{state: make(mapiSyncState, 4)}
	var lineages map[string][]byte
	if tweaks, ok := b.store.(mapiLineageStore); ok {
		lineages, err = tweaks.MAPISyncLineages(ctx, b.user.ID, mapiSyncScope(s.kind, scope))
		if err != nil {
			return nil, mapiCallFailed
		}
	}
	if folder.shared && s.kind == mapiSyncContents {
		final.sharedFolders = append(final.sharedFolders, folder)
	}
	for _, item := range items {
		if s.kind == mapiSyncHierarchy && item.inScope && item.folder.shared &&
			(item.folder.mailbox != "" || item.folder.collection != "") {
			final.sharedFolders = append(final.sharedFolders, item.folder)
		}
	}
	present := make(mapiIDSet, 0, len(items))
	seen := make(mapiIDSet, 0, len(items))
	read := make(mapiIDSet, 0, len(items))
	for _, item := range items {
		if s.kind == mapiSyncHierarchy && !item.inScope {
			continue
		}
		id := mapiGlobalCounter(item.objectID)
		number := versions[item.id]
		present = append(present, mapiIDRange{id, id})
		seen = append(seen, mapiIDRange{number.Content, number.Content})
		wasKnown := s.initial[mapiSyncGiven].has(id)
		if !wasKnown || !s.initial[mapiSyncSeen].has(number.Content) {
			item.change, item.lineage = number.Content, lineages[item.id]
			final.changes = append(final.changes, item)
		} else if s.flags&mapiSyncRead != 0 && !s.initial[mapiSyncSeenRead].has(number.Read) {
			if item.read {
				final.read = append(final.read, mapiIDRange{id, id})
			} else {
				final.unread = append(final.unread, mapiIDRange{id, id})
			}
		}
		if s.flags&mapiSyncRead != 0 {
			read = append(read, mapiIDRange{number.Read, number.Read})
		}
	}
	present = mapiNormalizeIDSet(present)
	if s.flags&mapiSyncNoDelete != 0 {
		present = mapiNormalizeIDSet(append(present, s.initial[mapiSyncGiven]...))
	} else {
		final.deleted = s.initial[mapiSyncGiven].minus(present)
	}
	if len(present) > mapiSyncMaxRanges || len(final.deleted) > mapiSyncMaxRanges {
		return nil, mapiOutOfMemory
	}
	final.state[mapiSyncGiven] = present
	final.state[mapiSyncSeen] = mapiNormalizeIDSet(append(seen, s.initial[mapiSyncSeen]...))
	final.state[mapiSyncSeenFAI] = s.initial[mapiSyncSeenFAI]
	final.state[mapiSyncSeenRead] = mapiNormalizeIDSet(append(read, s.initial[mapiSyncSeenRead]...))
	if len(final.state[mapiSyncSeen]) > mapiSyncMaxRanges || len(final.state[mapiSyncSeenRead]) > mapiSyncMaxRanges {
		return nil, mapiOutOfMemory
	}
	if s.kind == mapiSyncContents {
		if status := b.mergeAssociated(ctx, folder, s, final); status != 0 {
			return nil, status
		}
	}
	final.read, final.unread = mapiNormalizeIDSet(final.read), mapiNormalizeIDSet(final.unread)
	return final, 0
}

func mapiSyncScope(kind byte, fid uint64) string {
	return fmt.Sprintf("%d:%016x", kind, fid)
}

func (b *mapiROPBatch) syncItems(ctx context.Context, folder mapiFolder, s *mapiSyncContext) ([]mapiSyncItem, uint32) {
	var items []mapiSyncItem
	if s.kind == mapiSyncHierarchy {
		children := make(map[uint64][]mapiFolder)
		for _, id := range b.tree.order {
			f := b.tree.folders[id]
			children[f.parent] = append(children[f.parent], f)
		}
		root := b.tree.special[0]
		queue := append([]mapiFolder(nil), children[root]...)
		inScope := map[uint64]bool{folder.fid: true}
		for i := 0; i < len(queue); i++ {
			if len(queue) > mapiSyncMaxObjects {
				return nil, mapiOutOfMemory
			}
			f := queue[i]
			subfolders := children[f.fid]
			inScope[f.fid] = inScope[f.fid] || inScope[f.parent]
			queue = append(queue, subfolders...)
			revision := b.tree.hierarchyRevision(f, len(subfolders) != 0)
			items = append(items, mapiSyncItem{
				id: fmt.Sprintf("%016x", f.fid), objectID: f.fid, folder: f, childFolders: len(subfolders) != 0, inScope: inScope[f.parent],
				revision: revision,
				modified: time.Unix(0, 0).UTC(),
			})
		}
	} else if folder.mailbox != "" {
		messages, err := b.store.ListMessages(ctx, folder.mailbox)
		if err != nil {
			return nil, mapiCallFailed
		}
		if len(messages) > mapiSyncMaxObjects {
			return nil, mapiOutOfMemory
		}
		for _, msg := range messages {
			if storage.HasFlag(msg.Flags, `\Deleted`) {
				continue
			}
			items = append(items, mapiSyncItem{
				id: msg.ID, objectID: b.messageID(msg.ID), folder: folder,
				message: msg, revision: storage.MAPIMessageRevision(msg), modified: msg.InternalDate, read: storage.HasFlag(msg.Flags, `\Seen`),
			})
		}
	} else if folder.collection != "" {
		ids, ok := b.pimIDsForFolder(ctx, folder)
		if !ok {
			return nil, mapiCallFailed
		}
		if len(ids) > mapiSyncMaxObjects {
			return nil, mapiOutOfMemory
		}
		for _, id := range ids {
			record := b.loadPIM(ctx, folder, id)
			if record == nil {
				// Do not confirm a deletion when the listing and object read disagree.
				return nil, mapiCallFailed
			}
			items = append(items, mapiSyncItem{
				id: id, objectID: b.messageID(id), folder: folder, pim: record,
				revision: record.version, modified: record.updated, read: true,
			})
		}
	}
	return items, 0
}

// Check the version that supplied these bytes, not just the current ACL.
// The original object can disappear between two GetBuffer requests.
func (b *mapiROPBatch) sharedVersionVisible(ctx context.Context, folder mapiFolder, id, revision string) bool {
	if folder.mailbox != "" {
		m, err := b.store.GetMessageByID(ctx, id)
		return err == nil && m != nil && m.MailboxID == folder.mailbox && !storage.HasFlag(m.Flags, "\\Deleted") && storage.MAPIMessageRevision(m) == revision
	}
	record := b.loadPIM(ctx, folder, id)
	return record != nil && record.version == revision
}

func (b *mapiROPBatch) getSyncBuffer(ctx context.Context, r *mapiReader, handle uint32, index int, object mapiObject, budget int) ([]byte, uint32) {
	limit := int(r.number(2))
	if limit == 0xbabe {
		limit = int(r.number(2))
	}
	const header = 15
	if budget < header {
		return nil, mapiBufferSmall
	}
	if object.kind == mapiCopyObject {
		if object.destination != nil {
			return mapiSyncBufferResponse(index, mapiInvalidObject, 0, 0, 0, nil), 0
		}
		if object.folder != 0 && !b.folderAllowed(ctx, b.tree.folders[object.folder]) {
			return mapiSyncBufferResponse(index, mapiAccessDenied, 0, 0, 0, nil), 0
		}
		return b.getCopyBuffer(ctx, handle, index, object, min(limit, budget-header)), 0
	}
	if object.kind != mapiSyncObject || object.sync.collector || object.sync.upload.tag != 0 {
		return mapiSyncBufferResponse(index, mapiInvalidObject, 0, 0, 0, nil), 0
	}
	s := *object.sync
	if s.snapshot == nil {
		active := 0
		for _, other := range b.handles {
			if other.sync != nil && other.sync.snapshot != nil && !other.sync.done && !other.sync.stateOnly {
				active++
			}
		}
		if active >= 4 {
			return mapiSyncBufferResponse(index, mapiOutOfMemory, 0, 0, 0, nil), 0
		}
		snapshot, status := b.getSyncSnapshot(ctx, object.folder, &s)
		if status != 0 {
			return mapiSyncBufferResponse(index, status, 0, 0, 0, nil), 0
		}
		s.snapshot = snapshot
		s.total = len(snapshot.changes) + 1
	}
	for _, folder := range s.snapshot.sharedFolders {
		if !mapiCheckFolderAccess(ctx, b.store, b.user, folder) {
			return mapiSyncBufferResponse(index, mapiAccessDenied, 0, 0, 0, nil), 0
		}
	}
	limit = min(limit, budget-header)
	var data []byte
	for !s.done && len(data) < limit {
		if len(s.fragment.data) == 0 {
			if s.next == len(s.snapshot.changes) {
				s.fragment = b.syncFinalFragment(&s)
			} else {
				fragment, status := b.syncChangeFragment(ctx, &s, s.snapshot.changes[s.next])
				if status != 0 {
					return mapiSyncBufferResponse(index, status, 0, 0, 0, nil), 0
				}
				s.fragment = fragment
				item := s.snapshot.changes[s.next]
				if s.kind == mapiSyncContents {
					b.rememberObject(item.folder.fid, item.id)
				}
			}
		}
		if s.kind == mapiSyncContents && s.next < len(s.snapshot.changes) {
			item := s.snapshot.changes[s.next]
			if item.folder.shared && !b.sharedVersionVisible(ctx, item.folder, item.id, item.revision) {
				return mapiSyncBufferResponse(index, mapiAccessDenied, 0, 0, 0, nil), 0
			}
		}
		end := s.fragment.split(s.fragmentPos, limit-len(data))
		if end == s.fragmentPos {
			break
		}
		data = append(data, s.fragment.data[s.fragmentPos:end]...)
		s.fragmentPos = end
		if end == len(s.fragment.data) {
			s.fragment = mapiFastFragment{}
			s.fragmentPos = 0
			s.next++
			s.done = s.next == s.total
			if s.done {
				s.snapshot = &mapiSyncSnapshot{state: s.snapshot.state, sharedFolders: s.snapshot.sharedFolders}
				s.initial = nil
			}
		}
	}
	transferStatus := uint16(1)
	if s.done {
		transferStatus = 3
	} else if len(data) == 0 {
		transferStatus = 2
	}
	object.sync = &s
	b.handles[handle] = object
	return mapiSyncBufferResponse(index, 0, transferStatus, s.next, s.total, data), 0
}

func mapiSyncBufferResponse(index int, status uint32, transfer uint16, next, total int, data []byte) []byte {
	out := binary.LittleEndian.AppendUint16(mapiROPResult(ropFastTransferGetBuffer, index, status), transfer)
	out = binary.LittleEndian.AppendUint16(out, uint16(next))
	out = binary.LittleEndian.AppendUint16(out, uint16(total))
	out = binary.LittleEndian.AppendUint16(append(out, 0), uint16(len(data)))
	return append(out, data...)
}
