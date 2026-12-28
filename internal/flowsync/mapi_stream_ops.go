// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"encoding/binary"
	"slices"
	"sync"
	"time"

	"github.com/tayga/tms/internal/storage"
)

// MS-OXCPRPT 3.2.5.24. Clones have independent positions and share bytes.
// Replace aliases in this batch alone to leave the Execute snapshot intact.
func (b *mapiROPBatch) replaceStream(handle uint32, o mapiObject) {
	old := b.handles[handle].stream
	if old != nil && old != o.stream {
		for id, peer := range b.handles {
			if peer.stream == old {
				peer.stream = o.stream
				b.handles[id] = peer
			}
		}
	}
	b.handles[handle] = o
}

const (
	mapiNetworkError = 0x80040115
	maxStreamRegions = 4096
)

// FIDs in a shared tree are relative to the viewer. Use the backing mailbox
// or collection ID when available, so owner and delegates see the same locks.
type streamKey struct {
	tenant, owner, mailbox, collection, id string
	folder, key                            uint64
	tag                                    uint32
	part                                   int
	private                                *lockSession
	parent                                 uint32
}

func (b *mapiROPBatch) streamKey(o mapiObject) streamKey {
	f := b.tree.folders[o.folder]
	k := streamKey{tenant: b.user.TenantID, owner: f.owner, mailbox: f.mailbox, collection: f.collection, part: o.part, tag: o.tag, id: o.pimID}
	if k.owner == "" {
		k.owner = b.user.ID
	}
	if f.mailbox == "" && f.collection == "" {
		k.folder = o.folder
	}
	if o.message != nil {
		k.id = o.message.ID
	}
	if o.stream != nil {
		parent := b.handles[o.stream.parent]
		if parent.kind == mapiOutAttachmentObject {
			k.part = parent.part
			parent = b.handles[parent.attachmentParent]
		}
		if parent.associated != nil {
			k.key = parent.associated.key
		}
		if parent.draft != nil {
			k.id = parent.draft.id
		}
		if k.id == "" && k.key == 0 {
			k.private = b.locks
			k.parent = o.stream.parent
		}
	}
	return k
}

type lockSession struct {
	last     time.Time
	busy     bool
	held     int // Includes provisional grants until Execute completes.
	revoking int
	expired  []region
	discard  map[streamKey]bool
}

type region struct {
	key           streamKey
	owner         *lockSession
	handle        uint32
	lo, hi, flags uint64
	pending       bool
	retiring      *lockSession
}

func (v region) overlaps(key streamKey, lo, hi uint64) bool {
	return v.key == key && lo < v.hi && hi > v.lo
}

// Reservations and removals are provisional until Execute validates the
// entire ROP list. Never hold the registry mutex over database or MIME work.
var mapiLocks struct {
	sync.Mutex
	active []region
}
var mapiLockChanged = sync.NewCond(&mapiLocks.Mutex)

func (s *mapiMailboxSession) beginStreamActivity(now time.Time, user *storage.User) {
	if s.locks == nil {
		s.locks = &lockSession{}
	}
	owner := s.locks
	mapiLocks.Lock()
	// Only an idle session can be superseded. If it comes back while the
	// replacement is pending, wait for that Execute's commit or rollback.
	for owner.revoking > 0 {
		mapiLockChanged.Wait()
	}
	owner.busy, owner.last = true, now
	discard := owner.discard
	owner.discard = nil
	mapiLocks.Unlock()
	if len(discard) == 0 {
		return
	}
	b := mapiROPBatch{mapiMailboxSession: *s, user: user}
	for h, o := range s.handles {
		if o.stream == nil || !o.stream.dirty || !discard[b.streamKey(o)] {
			continue
		}
		next := *o.stream
		next.data, _ = draftStreamData(b.handles[next.parent], o.tag)
		next.dirty = false
		o.stream = &next
		b.replaceStream(h, o)
	}
}

func (s *mapiMailboxSession) endStreamActivity() {
	mapiLocks.Lock()
	defer mapiLocks.Unlock()
	s.locks.busy = false
	if s.locks.held == 0 {
		return
	}
	// A newly saved associated item now has a stable property identity.
	for i := range mapiLocks.active {
		v := &mapiLocks.active[i]
		if v.key.private == s.locks {
			if a := s.handles[v.key.parent].associated; a != nil && a.key != 0 {
				v.key.key, v.key.private, v.key.parent = a.key, nil, 0
			}
		}
	}
}

func (s *mapiMailboxSession) releaseStreamLocks() {
	if s.locks == nil {
		return
	}
	mapiLocks.Lock()
	defer mapiLocks.Unlock()
	if s.locks.held == 0 {
		return
	}
	mapiLocks.active = slices.DeleteFunc(mapiLocks.active, func(v region) bool { return v.owner == s.locks })
	s.locks.held = 0
	if s.locks.revoking > 0 {
		s.locks.revoking = 0
		mapiLockChanged.Broadcast()
	}
}

func (b *mapiROPBatch) finishLocks(commit bool) {
	// Deleting an attachment or releasing its draft can remove the
	// stream's parent indirectly.
	if commit {
		for h, o := range b.handles {
			if o.stream != nil && b.handles[o.stream.parent].kind == 0 {
				delete(b.handles, h)
			}
		}
	}
	mapiLocks.Lock()
	defer mapiLocks.Unlock()
	if b.locks == nil || b.locks.held == 0 && len(b.locks.expired) == 0 {
		return
	}
	kept := mapiLocks.active[:0]
	for _, v := range mapiLocks.active {
		if v.retiring == b.locks {
			v.retiring = nil
			if v.owner != b.locks {
				v.owner.revoking--
				if v.owner.revoking == 0 {
					mapiLockChanged.Broadcast()
				}
				if commit {
					v.owner.expired = append(v.owner.expired, v)
					if v.owner.discard == nil {
						v.owner.discard = make(map[streamKey]bool)
					}
					v.owner.discard[v.key] = true
				}
			}
			if commit {
				v.owner.held--
				continue
			}
		}
		if v.owner == b.locks {
			if v.pending && !commit || commit && b.handles[v.handle].kind != mapiStreamObject {
				v.owner.held--
				continue
			}
			v.pending = false
		}
		kept = append(kept, v)
	}
	clear(mapiLocks.active[len(kept):])
	mapiLocks.active = kept
	if commit && len(b.locks.expired) > 0 {
		live := make(map[streamKey]bool)
		for _, o := range b.handles {
			if o.kind == mapiStreamObject {
				live[b.streamKey(o)] = true
			}
		}
		b.locks.expired = slices.DeleteFunc(b.locks.expired, func(v region) bool { return !live[v.key] })
	}
}

// A lost lock also covers bytes discarded when the old owner resumes.
// A read there must report NetworkError even if those bytes are now past EOF.
func (b *mapiROPBatch) checkReadRegion(o mapiObject, length int, requested uint64) uint32 {
	lo := uint64(o.position)
	return b.regionAccess(o, lo, lo+uint64(length), lo+min(requested, ^uint64(0)-lo), false)
}

func (b *mapiROPBatch) checkWriteRegion(o mapiObject, lo, hi uint64) uint32 {
	return b.regionAccess(o, lo, hi, hi, true)
}

func (b *mapiROPBatch) regionAccess(o mapiObject, lo, hi, requestedEnd uint64, write bool) uint32 {
	if b.locks == nil || requestedEnd <= lo {
		return 0
	}
	key := b.streamKey(o)
	mapiLocks.Lock()
	defer mapiLocks.Unlock()
	for _, v := range b.locks.expired {
		if v.overlaps(key, lo, requestedEnd) {
			return mapiNetworkError
		}
	}
	if hi > lo {
		for _, v := range mapiLocks.active {
			if v.owner != b.locks && v.retiring != b.locks && (write || v.flags != 1) && v.overlaps(key, lo, hi) {
				return mapiAccessDenied
			}
		}
	}
	return 0
}

// MS-OXCPRPT 3.2.5.21-22. Expire only overlapping locks. Test for live
// conflicts before staging any changes, including to a previous owner.
func (c *mapiCall) changeRegion(o mapiObject, lo, hi, flags uint64) uint32 {
	key := c.streamKey(o)
	mapiLocks.Lock()
	defer mapiLocks.Unlock()
	for _, v := range c.locks.expired {
		if v.overlaps(key, lo, hi) {
			return mapiNetworkError
		}
	}
	if c.op == ropUnlockRegionStream {
		for i := range mapiLocks.active {
			v := &mapiLocks.active[i]
			if v.owner == c.locks && v.key == key && v.lo == lo && v.hi == hi && v.flags == flags {
				v.retiring = c.locks
			}
		}
		return 0
	}
	for _, v := range mapiLocks.active {
		if !v.overlaps(key, lo, hi) || v.retiring == c.locks {
			continue
		}
		if v.owner == c.locks && c.handles[v.handle].kind != mapiStreamObject {
			continue
		}
		if v.owner == c.locks || v.retiring != nil || v.owner.busy || c.now.Sub(v.owner.last) <= 30*time.Second {
			return mapiAccessDenied
		}
	}
	// Include expired locks in the owner limit, so repeatedly losing
	// disjoint ranges cannot grow a session without bound.
	if len(mapiLocks.active) >= maxStreamRegions || c.locks.held+len(c.locks.expired) >= maxStreamRegions {
		return mapiOutOfMemory
	}
	for i := range mapiLocks.active {
		v := &mapiLocks.active[i]
		if v.overlaps(key, lo, hi) && v.retiring == nil {
			v.retiring = c.locks
			if v.owner != c.locks {
				v.owner.revoking++
			}
		}
	}
	c.locks.held++
	mapiLocks.active = append(mapiLocks.active, region{key: key, owner: c.locks, handle: c.handle, lo: lo, hi: hi, flags: flags, pending: true})
	return 0
}

func (c *mapiCall) streamOperation() []byte {
	r, o := c.r, c.object
	switch c.op {
	case ropCloneStream:
		idx := int(r.number(1))
		if r.bad || o.kind != mapiStreamObject || o.stream != nil && c.handles[o.stream.parent].kind == 0 {
			return mapiROPResult(c.op, idx, mapiInvalidObject)
		}
		if !c.folderAllowed(c.ctx, c.tree.folders[o.folder]) {
			return mapiROPResult(c.op, idx, mapiAccessDenied)
		}
		return mapiROPResult(c.op, idx, c.addHandle(idx, o))
	case ropCopyToStream:
		idx, n := int(r.number(1)), r.number(8)
		count, code := c.copyStream(idx, n)
		out := c.result(code)
		if code == mapiNullDestination {
			out = binary.LittleEndian.AppendUint32(out, uint32(idx))
		}
		out = binary.LittleEndian.AppendUint64(out, uint64(count))
		return binary.LittleEndian.AppendUint64(out, uint64(count))
	}
	offset, size, flags := r.number(8), r.number(8), r.number(4)
	if o.kind != mapiStreamObject || c.locks == nil || o.stream != nil && c.handles[o.stream.parent].kind == 0 {
		return c.result(mapiInvalidObject)
	}
	if r.bad || size == 0 || offset+size < offset {
		return c.result(mapiInvalidParameter)
	}
	if !c.folderAllowed(c.ctx, c.tree.folders[o.folder]) {
		return c.result(mapiAccessDenied)
	}
	return c.result(c.changeRegion(o, offset, offset+size, flags))
}

// Read from the old value even for overlapping ranges in a cloned stream.
// Publish both positions and the destination only after all checks succeed.
func (c *mapiCall) copyStream(idx int, n uint64) (int, uint32) {
	o := c.object
	dh, dst := c.target(idx)
	if c.r.bad || o.kind != mapiStreamObject {
		return 0, mapiInvalidObject
	}
	if dst.kind == 0 {
		return 0, mapiNullDestination
	}
	if dst.kind != mapiStreamObject {
		return 0, mapiInvalidObject
	}
	if dh == c.handle {
		return 0, mapiInvalidParameter
	}
	if !c.folderAllowed(c.ctx, c.tree.folders[o.folder]) || !c.folderAllowed(c.ctx, c.tree.folders[dst.folder]) ||
		dst.stream == nil || !dst.stream.writable || !c.streamWritable(dst.stream.parent, c.handles[dst.stream.parent]) {
		return 0, mapiAccessDenied
	}
	data, ok := c.streamValue(c.ctx, o)
	if !ok {
		return 0, mapiNotFound
	}
	count := int(min(n, uint64(max(0, len(data)-o.position))))
	if code := c.checkReadRegion(o, count, n); code != 0 || count == 0 {
		return 0, code
	}
	end := dst.position + count
	if code := c.checkWriteRegion(dst, uint64(min(dst.position, len(dst.stream.data))), uint64(end)); code != 0 {
		return 0, code
	}
	size := max(len(dst.stream.data), end)
	if !c.fitsStream(dh, dst, uint64(size)) {
		return 0, mapiOutOfMemory
	}
	next := *dst.stream
	next.data = make([]byte, size)
	copy(next.data, dst.stream.data)
	copy(next.data[dst.position:], data[o.position:o.position+count])
	next.dirty = true
	dst.stream = &next
	dst.position = end
	o.position += count
	c.handles[c.handle] = o
	c.replaceStream(dh, dst)
	return count, 0
}
