// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"fmt"
	"maps"
	"slices"
)

// MS-OXCFXICS 2.2.3.1.1.1. Unlike synchronization, CopyTo on a
// message produces messageContent without an ICS envelope or sync state.
func (b *mapiROPBatch) fastTransferCopyTo(ctx context.Context, r *mapiReader, object mapiObject) []byte {
	output, level := int(r.number(1)), r.number(1)
	flags, send := uint32(r.number(4)), byte(r.number(1))
	exclude := mapiReadTags(r, int(r.number(2)))
	reply := func(code uint32) []byte { return mapiROPResult(ropFastTransferCopyTo, output, code) }
	if r.bad || output >= len(b.indices)/4 {
		return reply(mapiBadROP)
	}
	if trace := traceRequestFromContext(ctx); trace != nil && len(trace.MAPICopySources) < mapiMaxLoggedReads {
		trace.MAPICopySources = append(trace.MAPICopySources, fmt.Sprintf("%s:level=%d:flags=0x%08x:send=0x%02x:excluded=%d",
			b.propertyObjectRole(object), level, flags, send, len(exclude)))
	}
	if object.kind == 0 {
		return reply(mapiInvalidObject)
	}
	if object.kind != mapiAssociatedObject {
		return reply(mapiNotSupported)
	}
	if folder, ok := b.tree.folders[object.folder]; !ok || folder.shared || !b.folderAllowed(ctx, folder) {
		return reply(mapiAccessDenied)
	}
	// Support BestBody and the documented ignored bits. Server-to-server
	// uploads use a separate code page encoding.
	if flags&^(0x2000|0x060e) != 0 {
		return reply(mapiInvalidParameter)
	}
	if send&0x02 != 0 {
		return reply(mapiNotSupported)
	}
	if object.associated == nil || object.imported == nil || object.imported.before.Counter == 0 || b.pendingSaves[object.imported] != nil {
		return reply(mapiInvalidObject)
	}
	active := 0
	for _, h := range b.handles {
		if h.copySource != nil {
			active++
		}
	}
	if active >= 4 {
		return reply(mapiOutOfMemory)
	}
	// Keep an immutable snapshot. The client can release the input handle
	// before requesting subsequent buffers.
	var f mapiFastFragment
	filter := mapiSyncContext{tags: exclude}
	view := object.associated
	change := mapiXID(b.syncReplica(), object.imported.before.Counter)
	pcl, ok := mapiReadPCL(object.imported.lineage)
	if !ok || !pcl.include(change) {
		return reply(mapiCallFailed)
	}
	for _, tag := range slices.Sorted(maps.Keys(view.values)) {
		id := uint16(tag >> 16)
		// MS-OXCFXICS 3.2.5.12 excludes provider-internal properties.
		if id >= 0x6600 && id <= 0x67ff || !filter.includes(tag) {
			continue
		}
		if id >= 0x8000 && f.names == nil {
			if !b.loadNames(ctx) {
				return reply(mapiCallFailed)
			}
			f.names = b.names.names
		}
		tag, value, ok := mapiCopyStrings(tag, view.values[tag], send)
		if !ok || !f.associatedProperty(tag, value) {
			return reply(mapiCallFailed)
		}
	}
	f.names = nil
	if filter.includes(fxModified) {
		f.property(fxModified, mapiFileTime(view.modified))
	}
	if filter.includes(fxSourceKey) {
		f.property(fxSourceKey, mapiXID(b.syncReplica(), view.key))
	}
	if filter.includes(fxChangeKey) {
		f.property(fxChangeKey, change)
	}
	if filter.includes(fxPredecessor) {
		f.property(fxPredecessor, pcl.marshal())
	}
	if level == 0 {
		// Private views have empty child collections. Distinguish an empty
		// collection from one the caller excluded (MS-OXCFXICS 3.2.5.10).
		for _, tag := range []uint32{fxRecipients, fxAttachments} {
			if filter.includes(tag) {
				f.property(fxDeleteProp, mapiWords(tag))
			}
		}
	}
	return reply(b.addHandle(output, mapiObject{kind: mapiCopyObject, logon: object.logon, folder: object.folder, copySource: &f}))
}

// The associated-property reader uses Windows-1252 for String8. Unicode
// preserves the stored type, while ForceUnicode converts String8 as well.
func mapiCopyStrings(tag uint32, value []byte, send byte) (uint32, []byte, bool) {
	kind := uint16(tag) &^ 0x1000
	if kind != 0x001e && kind != 0x001f {
		return tag, value, true
	}
	wide := send&8 != 0 || send&1 != 0 && kind == 0x001f
	if wide == (kind == 0x001f) {
		return tag, value, true
	}
	r := mapiReader{data: value}
	count := uint64(1)
	var out []byte
	if tag&0x1000 != 0 {
		count = r.number(4)
		if r.bad || count > 4096 {
			return 0, nil, false
		}
		out = mapiWords(uint32(count))
	}
	for range count {
		text := mapiDraftString(&r, !wide, 1252)
		if r.bad {
			return 0, nil, false
		}
		if wide {
			out = mapiUnicode(out, text)
		} else {
			raw := mapiDirectoryString(text, 1252)
			if raw == nil {
				return 0, nil, false
			}
			out = append(out, raw...)
		}
	}
	// The two string types differ only in their low bit.
	return tag ^ 1, out, len(r.data) == 0
}

func (b *mapiROPBatch) getCopyBuffer(handle uint32, index int, object mapiObject, limit int) []byte {
	f := object.copySource
	if f == nil {
		return mapiSyncBufferResponse(index, 0, 3, 1, 1, nil)
	}
	start := object.position
	end := f.split(start, limit)
	status, progress := uint16(1), 0
	if end == len(f.data) {
		status, progress = 3, 1
		object.copySource = nil
	} else if end == start {
		status = 2
	}
	object.position = end
	b.handles[handle] = object
	return mapiSyncBufferResponse(index, 0, status, progress, 1, f.data[start:end])
}
