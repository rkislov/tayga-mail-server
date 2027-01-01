// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"encoding/binary"
	"slices"
)

const (
	fxStartTop     = 0x40090003
	fxStartSub     = 0x400a0003
	fxEndFolder    = 0x400b0003
	fxStartMessage = 0x400c0003
	fxEndMessage   = 0x400d0003
	fxStartFAI     = 0x40100003
	fxCopyLimit    = 16 << 20
)

type mapiFXDestination struct {
	parent  uint32
	pending []byte
}

func (c *mapiCall) transferOperation() []byte {
	r, o := c.r, c.object
	if c.op == ropFastTransferDestinationPutBuffer {
		return c.putTransfer(r.take(int(r.number(2))))
	}
	c.index = int(r.number(1))
	var ids []uint64
	if c.op == ropFastTransferSourceCopyMessages {
		ids = c.ids()
	}
	flags, send := byte(r.number(1)), byte(r.number(1))
	if r.bad || c.index >= len(c.indices)/4 {
		return c.result(mapiBadROP)
	}
	if o.kind == 0 {
		return c.result(mapiInvalidObject)
	}
	folder := c.tree.folders[o.folder]
	if !c.folderAllowed(c.ctx, folder) {
		return c.result(mapiAccessDenied)
	}
	active := 0
	for _, h := range c.handles {
		if h.copySource != nil || h.destination != nil {
			active++
		}
	}
	if active >= 4 {
		return c.result(mapiOutOfMemory)
	}
	next := mapiObject{kind: mapiCopyObject, logon: o.logon, folder: o.folder}
	if c.op == ropFastTransferDestinationConfigure {
		// SourceOperation and CopyFlags occupy these same two bytes.
		if flags < 1 || flags > 4 || send > 1 {
			return c.result(mapiInvalidParameter)
		}
		if flags > 2 || o.kind != mapiAssociatedObject && o.kind != mapiDraftObject && o.kind != mapiOutAttachmentObject {
			return c.result(mapiNotSupported)
		}
		if folder.shared || !c.streamWritable(c.handle, o) {
			return c.result(mapiAccessDenied)
		}
		next.destination = &mapiFXDestination{parent: c.handle}
		return c.result(c.addHandle(c.index, next))
	}
	if o.kind != mapiFolderObject {
		return c.result(mapiInvalidObject)
	}
	f := mapiFastFragment{useCPID: send&2 != 0}
	if c.op == ropFastTransferSourceCopyMessages {
		if len(ids) == 0 || flags&^0x37 != 0 {
			return c.result(mapiInvalidParameter)
		}
	} else if flags&^0x11 != 0 {
		return c.result(mapiInvalidParameter)
	}
	if code := c.exportFolder(&f, folder, ids, send, flags, 0); code != 0 {
		return c.result(code)
	}
	next.copySource = &f
	return c.result(c.addHandle(c.index, next))
}

func (c *mapiCall) exportFolder(f *mapiFastFragment, folder mapiFolder, ids []uint64, send byte, flags byte, depth int) uint32 {
	if depth > 64 || len(f.data) > fxCopyLimit {
		return mapiOutOfMemory
	}
	if !c.folderAllowed(c.ctx, folder) {
		return mapiAccessDenied
	}
	kind := uint32(0x1e)
	if send&0x0b != 0 {
		kind = 0x1f
	}
	if ids == nil {
		if depth == 0 {
			f.marker(fxStartTop)
		} else {
			f.marker(fxStartSub)
		}
		f.property(0x30010000|kind, mapiFXText(kind, folder.name))
		f.property(0x36130000|kind, mapiFXText(kind, c.folderContainerClass(c.ctx, folder)))
	}
	s := &mapiSyncContext{kind: mapiSyncContents, send: send, explicitMIDs: ids != nil}
	// SendEntryId must use the exact same change numbers and lineage
	// as ICS. Ordinary copies do not advance revision counters.
	var items []mapiSyncItem
	if flags&0x20 != 0 {
		s.flags = mapiSyncNormal | mapiSyncAssociated
		snapshot, code := c.getSyncSnapshot(c.ctx, folder.fid, s)
		if code != 0 {
			return code
		}
		items = snapshot.changes
	} else {
		normal, code := c.syncItems(c.ctx, folder, s)
		if code != 0 {
			return code
		}
		snapshot := &mapiSyncSnapshot{state: make(mapiSyncState), changes: normal}
		s.flags = mapiSyncNormal | mapiSyncAssociated
		if code := c.mergeAssociated(c.ctx, folder, s, snapshot); code != 0 {
			return code
		}
		items = snapshot.changes
	}
	wanted := map[uint64]bool{}
	for _, mid := range ids {
		wanted[mid] = true
	}
	for _, item := range items {
		if ids != nil && !wanted[item.objectID] {
			continue
		}
		delete(wanted, item.objectID)
		start := len(f.data)
		if c.ctx.Err() != nil {
			return mapiCallFailed
		}
		if item.associated != nil && !item.normalMetadata {
			f.marker(fxStartFAI)
		} else {
			f.marker(fxStartMessage)
		}
		if flags&0x20 != 0 {
			change := mapiCurrentChange(c.syncReplica(), item.change, item.changeKey)
			pcl, ok := mapiReadPCL(item.lineage)
			if !ok || !pcl.include(change) {
				return mapiCallFailed
			}
			f.property(fxSourceKey, mapiXID(c.syncReplica(), mapiGlobalCounter(item.objectID)))
			f.property(fxChangeKey, change)
			f.property(fxModified, mapiFileTime(item.modified))
			f.property(fxPredecessor, pcl.marshal())
			f.property(0x3a120102, c.appendEntryReplica(c.storeEntryID(7, folder.fid), item.objectID))
		}
		switch {
		case item.message != nil:
			if c.mail == nil || !c.syncMailProperties(f, s, item, kind) {
				return mapiCallFailed
			}
		case item.pim != nil:
			c.syncPIMProperties(f, s, item, kind)
		case item.associated != nil:
			if !c.transferProperties(c.ctx, f, s, item.associated, send, !item.normalMetadata && folder.fid == c.tree.special[4]) {
				return mapiCallFailed
			}
		default:
			return mapiNotSupported
		}
		f.marker(fxEndMessage)
		if folder.shared {
			f.shared = append(f.shared, mapiSharedRange{start, len(f.data), item.id, item.revision})
		}
		if len(f.data) > fxCopyLimit {
			return mapiOutOfMemory
		}
	}
	if len(wanted) != 0 {
		return mapiNotFound
	}
	if ids == nil {
		if flags&16 != 0 {
			for _, child := range c.visibleChildren(c.ctx, folder.fid, false) {
				if child.shared {
					return mapiAccessDenied
				}
				if code := c.exportFolder(f, child, nil, send, flags, depth+1); code != 0 {
					return code
				}
			}
		}
		f.marker(fxEndFolder)
	}
	return 0
}

// MS-OXCFXICS 2.2.4.1. Retain only the unfinished token. Complete
// properties update the private edit, never the persisted message.
func (c *mapiCall) putTransfer(buf []byte) []byte {
	reply := func(code uint32, used int) []byte {
		var status byte = 1
		if code != 0 {
			status = 0
		}
		return binary.LittleEndian.AppendUint16(append(c.result(code), status, 0, 0, 0, 0, 0, 0), uint16(used))
	}
	o := c.object
	if c.r.bad || len(buf) == 0 {
		return reply(mapiInvalidParameter, 0)
	}
	if o.kind != mapiCopyObject || o.destination == nil {
		return reply(mapiInvalidObject, 0)
	}
	dst := *o.destination
	target := c.handles[dst.parent]
	if target.kind == 0 || target.logon != o.logon || target.folder != o.folder || !c.streamWritable(dst.parent, target) {
		return reply(mapiAccessDenied, 0)
	}
	data := append(slices.Clone(dst.pending), buf...)
	if len(data) > 1<<20 {
		return reply(mapiOutOfMemory, 0)
	}
	block := []byte{0, 0}
	count := 0
	for len(data) >= 4 {
		raw := mapiReader{data: data}
		tag := uint32(raw.number(4))
		if tag>>16 >= 0x8000 {
			guid := raw.take(16)
			k := byte(raw.number(1))
			if raw.bad {
				break
			}
			name := append([]byte{k}, guid...)
			switch k {
			case 0:
				name = append(name, raw.take(4)...)
			case 1:
				start := raw.data
				for !raw.bad && raw.number(2) != 0 {
				}
				if raw.bad {
					break
				}
				n := len(start) - len(raw.data)
				if n > 255 {
					return reply(mapiInvalidParameter, 0)
				}
				name = append(append(name, byte(n)), start[:n]...)
			default:
				return reply(mapiInvalidParameter, 0)
			}
			if raw.bad {
				break
			}
			if !c.loadNames(c.ctx) {
				return reply(mapiCallFailed, 0)
			}
			id, code := c.resolveName(name, false)
			if code != 0 || id == 0 {
				return reply(mapiNotFound, 0)
			}
			tag = uint32(id)<<16 | tag&65535
		}
		var v []byte
		switch uint16(tag) {
		case 0x8000 + 1200:
			tag = tag&0xffff0000 | 0x001f
		case 0x8000 + 1252:
			tag = tag&0xffff0000 | 0x001e
		}
		kind := uint16(tag)
		switch kind {
		case 0x001e, 0x001f, 0x0102, 0xfb:
			size := int(raw.number(4))
			if size > 65535 {
				return reply(mapiOutOfMemory, 0)
			}
			v = raw.take(size)
			if !raw.bad {
				if kind == 0x0102 || kind == 0xfb {
					v = append(binary.LittleEndian.AppendUint16(nil, uint16(size)), v...)
				} else if size == 0 || v[size-1] != 0 || kind == 0x1f && (size%2 != 0 || v[size-2] != 0) {
					return reply(mapiInvalidParameter, 0)
				}
			}
		case 0xb:
			v = []byte{byte(raw.number(2))}
		case 2, 3, 4, 5, 6, 7, 0x14, 0x40, 0x48:
			v = mapiReadDraftValue(&raw, kind, 1252).raw
		default:
			return reply(mapiNotSupported, 0)
		}
		if raw.bad {
			break
		}
		data = raw.data
		if tag == fxDeleteProp {
			if target.kind != mapiAssociatedObject || !slices.Contains([]uint32{fxRecipients, fxAttachments}, binary.LittleEndian.Uint32(v)) {
				return reply(mapiNotSupported, 0)
			}
			continue
		}
		if tag == fxSourceKey || tag == fxChangeKey || tag == fxPredecessor || tag == fxModified {
			continue
		}
		if tag>>16 >= 0x4000 && tag>>16 <= 0x403f {
			return reply(mapiNotSupported, 0)
		}
		count++
		block = append(binary.LittleEndian.AppendUint32(block, tag), v...)
		if count > mapiMaxColumns || len(block) > 65535 {
			return reply(mapiOutOfMemory, 0)
		}
	}
	if count > 0 {
		binary.LittleEndian.PutUint16(block, uint16(count))
		req := mapiReader{data: append(binary.LittleEndian.AppendUint16(nil, uint16(len(block))), block...)}
		result := c.mutateProperties(ropSetProperties, c.index, dst.parent, target, &req)
		if len(result) != 8 || req.bad {
			c.handles[dst.parent] = target
			code := binary.LittleEndian.Uint32(result[2:])
			if code == 0 {
				code = mapiNotSupported
			}
			return reply(code, 0)
		}
	}
	dst.pending = slices.Clone(data)
	o.destination = &dst
	c.handles[c.handle] = o
	return reply(0, len(buf))
}
