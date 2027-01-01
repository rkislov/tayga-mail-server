// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
)

const ropFastTransferCopyProperties = 0x69

// MS-OXCFXICS 2.2.3.1.1.1 and 2.2.3.1.1.2. Unlike synchronization, CopyTo on a
// message produces messageContent without an ICS envelope or sync state.
func (b *mapiROPBatch) fastTransferCopyTo(ctx context.Context, r *mapiReader, op byte, object mapiObject) []byte {
	output, level := int(r.number(1)), r.number(1)
	width, valid := 4, uint32(0x260e)
	var filter mapiSyncContext
	list := "excluded"
	if op == ropFastTransferCopyProperties {
		width, valid = 1, 0x0e
		filter.flags = mapiSyncOnly
		list = "included"
	}
	flags, send := uint32(r.number(width)), byte(r.number(1))
	filter.tags = mapiReadTags(r, int(r.number(2)))
	reply := func(code uint32) []byte { return mapiROPResult(op, output, code) }
	if r.bad || output >= len(b.indices)/4 {
		return reply(mapiBadROP)
	}
	if trace := traceRequestFromContext(ctx); trace != nil && len(trace.MAPICopySources) < mapiMaxLoggedReads {
		trace.MAPICopySources = append(trace.MAPICopySources, fmt.Sprintf("%s:level=%d:flags=0x%08x:send=0x%02x:%s=%d",
			b.propertyObjectRole(object), level, flags, send, list, len(filter.tags)))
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
	if flags&^valid != 0 {
		return reply(mapiInvalidParameter)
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
	f := mapiFastFragment{useCPID: send&2 != 0}
	view := object.associated
	if trace := traceRequestFromContext(ctx); trace != nil && !view.normal && object.folder == b.tree.special[4] && bytes.Equal(view.property(0x001a001f), mapiUnicode(nil, listSettingsClass)) {
		trace.MAPIEmptyListSettings = new(bool)
		*trace.MAPIEmptyListSettings = emptyListSettings(view.values)
	}
	change := mapiCurrentChange(b.syncReplica(), object.imported.before.Counter, view.changeKey)
	pcl, ok := mapiReadPCL(object.imported.lineage)
	if !ok || !pcl.include(change) {
		return reply(mapiCallFailed)
	}
	if !b.transferProperties(ctx, &f, &filter, view.values, send, !view.normal && object.folder == b.tree.special[4]) {
		return reply(mapiCallFailed)
	}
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
		f.emptyChildren(&filter)
	}
	return reply(b.addHandle(output, mapiObject{kind: mapiCopyObject, logon: object.logon, folder: object.folder, copySource: &f}))
}

// Copy and ICS must serialize the same metadata with the same filters.
// User-supplied properties never override the server-owned change header.
func (b *mapiROPBatch) transferProperties(ctx context.Context, f *mapiFastFragment, filter *mapiSyncContext, values map[uint32][]byte, send byte, inboxFAI bool) bool {
	for _, tag := range slices.Sorted(maps.Keys(values)) {
		id := uint16(tag >> 16)
		// MS-OXCFXICS 2.2.4.3.20 and 3.2.5.12. Property errors are
		// results of individual reads and must not enter a transfer.
		if uint16(tag) == 0x000a || id >= 0x6600 && id <= 0x67ff || !filter.includes(tag) {
			continue
		}
		if id >= 0x8000 && f.names == nil {
			if !b.loadNames(ctx) {
				return false
			}
			f.names = b.names.names
		}
		tag, value, ok := mapiCopyStrings(tag, values[tag], send)
		if !ok || !f.associatedProperty(tag, value) {
			return false
		}
	}
	// Keep the binary value advertised by GetProps/GetPropList on a
	// list-settings message consistent with an unfiltered transfer. A
	// stored value (even an empty one) was already serialized above.
	const optional = 0x0e0b0102
	view := associatedEdit{values: values}
	if _, stored := values[optional]; inboxFAI && !stored && filter.includes(optional) && bytes.Equal(view.property(0x001a001f), mapiUnicode(nil, listSettingsClass)) {
		if !f.associatedProperty(optional, view.property(optional)) {
			return false
		}
	}
	f.names = nil
	return true
}

// MS-OXCFXICS 3.2.5.10. A filtered collection must not clear the client
// copy. An included but empty one must explicitly replace it.
func (f *mapiFastFragment) emptyChildren(filter *mapiSyncContext) {
	for _, tag := range []uint32{fxRecipients, fxAttachments} {
		if filter.includes(tag) {
			f.property(fxDeleteProp, mapiWords(tag))
		}
	}
}

// The associated-property reader uses Windows-1252 for String8. Unicode
// preserves the stored type, while ForceUnicode converts String8 as well.
func mapiCopyStrings(tag uint32, value []byte, send byte) (uint32, []byte, bool) {
	kind := uint16(tag) &^ 0x1000
	if kind != 0x001e && kind != 0x001f {
		return tag, value, true
	}
	wide := send&8 != 0 || send&3 != 0 && kind == 0x001f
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

func (b *mapiROPBatch) getCopyBuffer(ctx context.Context, handle uint32, index int, object mapiObject, limit int) []byte {
	f := object.copySource
	if f == nil {
		return mapiSyncBufferResponse(index, 0, 3, 1, 1, nil)
	}
	start := object.position
	end := f.split(start, limit)
	first := sort.Search(len(f.shared), func(i int) bool { return f.shared[i].end > start })
	for _, span := range f.shared[first:] {
		if span.start >= end {
			break
		}
		if !b.sharedVersionVisible(ctx, b.tree.folders[object.folder], span.id, span.revision) {
			return mapiSyncBufferResponse(index, mapiAccessDenied, 0, 0, 0, nil)
		}
	}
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
