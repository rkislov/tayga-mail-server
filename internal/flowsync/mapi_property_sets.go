// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"maps"
	"slices"
)

// MS-OXCPRPT 3.2.5.1-3. Use the same access checks and value providers
// for explicit reads, enumeration and requests with PtypUnspecified.
const (
	ropGetPropertiesAll  = 0x08
	ropGetPropertiesList = 0x09
	ropDeleteProperties  = 0x0b
	ropQueryColumnsAll   = 0x37
)

func propertyCandidates(o mapiObject) []uint32 {
	tags := []uint32{0x0ff40003, 0x0ff70003, 0x0ffe0003}
	switch o.kind {
	case mapiLogonObject:
		tags = append(tags, 0x3001001f, 0x661b0102, 0x661c001f, 0x666d0003, 0x67070102, 0x341d001f, 0x0e5c000b, 0x35e20102, 0x35e40102, mapiAdditionalRenEntryIDsEx, mapiOSTID)
	case mapiFolderObject:
		tags = append(tags, 0x3001001f, 0x3004001f, 0x3613001f, 0x36da0102, mapiOSTID, mapiNetFolderFlags, 0x10f4000b, 0x3fe4000b, 0x3fe5000b, 0x36d81102, mapiAdditionalRenEntryIDsEx, 0x36e41102,
			fxSourceKey, fxParentSource, 0x67480014, 0x67490014, 0x36010003, mapiContentUnreadCount, mapiLocalCommitTimeMax, mapiDeletedCountTotal, 0x36170003, 0x36020003, 0x360a000b, 0x0fff0102, 0x0e090102,
			mapiAppointmentEntryID, mapiContactEntryID, mapiJournalEntryID, mapiNoteEntryID, mapiTaskEntryID, mapiDraftsEntryID)
	case mapiAssociatedObject:
		tags = append(tags, 0x67480014, 0x674a0014, 0x0ff60102, 0x0fff0102, 0x0e090102, fxParentSource, fxAssociated, fxSourceKey, fxChangeKey, fxPredecessor, fxModified)
		tags = append(tags, 0x0ff50003, 0x30050003, 0x674d0014, 0x674e0003, 0x0e0b0102)
		if o.associated != nil {
			tags = slices.AppendSeq(tags, maps.Keys(o.associated.values))
		}
	default:
		return nil
	}
	slices.Sort(tags)
	return slices.Compact(tags)
}

func (b *mapiROPBatch) enumerateProperties(ctx context.Context, r *mapiReader, op byte, index int, o mapiObject, budget int) ([]byte, uint32) {
	var limit int
	var unicode bool
	if op == ropGetPropertiesAll {
		limit, unicode = int(r.number(2)), r.number(2) != 0
	}
	if o.kind == 0 {
		return mapiROPResult(op, index, mapiInvalidObject), 0
	}
	tags := propertyCandidates(o)
	if tags == nil || b.pendingSaves[o.imported] != nil {
		// Do not advertise a partial property set or a provisional version.
		return mapiROPResult(op, index, mapiNotSupported), 0
	}
	if o.kind != mapiLogonObject && !b.folderAllowed(ctx, b.tree.folders[o.folder]) {
		return mapiROPResult(op, index, mapiAccessDenied), 0
	}
	type entry struct {
		tag  uint32
		data []byte
	}
	var props []entry
	minimum := 8
	for _, tag := range tags {
		value := b.property(ctx, o, tag)
		if value == nil {
			continue
		}
		if op == ropGetPropertiesAll {
			var send byte
			if unicode {
				send = 8
			}
			var ok bool
			tag, value, ok = mapiCopyStrings(tag, value, send)
			if !ok {
				return mapiROPResult(op, index, mapiCallFailed), 0
			}
			if limit != 0 && len(value) > limit {
				tag = tag&0xffff0000 | 0x000a
				value = mapiWords(mapiOutOfMemory)
			}
			minimum += min(len(value), 4)
		}
		minimum += 4
		props = append(props, entry{tag, value})
	}
	if minimum > budget {
		return nil, mapiBufferSmall
	}
	out := binary.LittleEndian.AppendUint16(mapiROPResult(op, index, 0), uint16(len(props)))
	spare := budget - minimum
	for _, e := range props {
		if op == ropGetPropertiesList {
			out = binary.LittleEndian.AppendUint32(out, e.tag)
			continue
		}
		// Reserve room for all subsequent tags and errors before writing a
		// variable-length value. An oversized value is still discoverable.
		extra := max(0, len(e.data)-4)
		if extra > spare {
			e.tag = e.tag&0xffff0000 | 0x000a
			e.data = mapiWords(mapiOutOfMemory)
		} else {
			spare -= extra
		}
		out = binary.LittleEndian.AppendUint32(out, e.tag)
		out = append(out, e.data...)
	}
	return out, 0
}

// MS-OXCPRPT 3.2.5.5. A delete changes this handle only. The existing
// SaveChangesMessage transaction persists the bag and checks the revision.
func (b *mapiROPBatch) deleteAssociatedProperties(ctx context.Context, r *mapiReader, handle uint32, index int, o mapiObject) []byte {
	tags := mapiReadTags(r, int(r.number(2)))
	reply := func(code uint32) []byte { return mapiROPResult(ropDeleteProperties, index, code) }
	if o.kind == 0 {
		return reply(mapiInvalidObject)
	}
	if o.kind != mapiAssociatedObject {
		return reply(mapiNotSupported)
	}
	if !b.streamWritable(handle, o) || !b.folderAllowed(ctx, b.tree.folders[o.folder]) {
		return reply(mapiAccessDenied)
	}
	next := *o.associated
	next.values = maps.Clone(next.values)
	out := append(reply(0), 0, 0)
	for i, tag := range tags {
		// Reject server-calculated values, including the compatibility value
		// exposed for empty configuration streams.
		protected := !associatedWritableTag(tag)
		switch tag >> 16 {
		case 0x0e0b, 0x0ff4, 0x0ff5, 0x0ff7, 0x0ffe, 0x3005, 0x674d, 0x674e:
			protected = true
		}
		if protected {
			out = binary.LittleEndian.AppendUint16(out, uint16(i))
			out = binary.LittleEndian.AppendUint32(out, tag)
			out = binary.LittleEndian.AppendUint32(out, mapiAccessDenied)
			continue
		}
		for t := range next.values {
			if t>>16 == tag>>16 {
				delete(next.values, t)
			}
		}
	}
	binary.LittleEndian.PutUint16(out[6:], uint16((len(out)-8)/10))
	o.associated = &next
	b.handles[handle] = o
	return out
}

// Column types of the row providers in mapi_tables, mapi_pim and mapi_streams.
// Keep optional columns even if this particular table has no rows.
func mapiRowColumns(kind mapiObjectKind, collection collectionKind) []uint32 {
	switch kind {
	case mapiFolderObject, mapiAssociatedObject:
		return propertyCandidates(mapiObject{kind: kind})
	case mapiPermissionObject:
		return []uint32{0x66710014, 0x6672001f, 0x66730003, 0x0fff0102, 0x0ff60102}
	case mapiRuleObject:
		return []uint32{0x0ff40003, 0x0ff70003, 0x66740014, 0x66760003, 0x66770003, 0x66780003, 0x667900fd, 0x668000fe, 0x6681001f, 0x6682001f, 0x66830003, 0x66840102}
	case mapiAttachmentObject, mapiOutAttachmentObject:
		return []uint32{0x0ff40003, 0x0ff70003, 0x0ffe0003, 0x0e210003, 0x0e200003, 0x37050003, 0x37010102, 0x37140003, 0x3001001f, 0x3704001f, 0x3707001f, 0x370e001f, 0x3712001f, 0x3713001f}
	case mapiMessageObject, mapiPIMObject:
		tags := []uint32{0x0ff40003, 0x0ff70003, 0x0ffe0003, 0x0ff50003, 0x30050003, 0x674d0014, 0x674e0003, 0x0ff60102,
			0x001a001f, 0x0037001f, 0x0e1d001f, 0x0e070003, 0x0fff0102, 0x0e090102, fxSourceKey, fxParentSource, 0x67480014, 0x674a0014, 0x30070040, 0x1000001f, 0x10130102}
		if kind == mapiMessageObject {
			return append(tags, 0x0070001f, 0x0c1a001f, 0x0c1f001f, 0x5d01001f, 0x0e04001f, 0x1035001f, 0x0e69000b, 0x00710102, 0x0e080003, 0x0e060040, 0x00390040, 0x0e1b000b, fxChangeKey)
		}
		tags = append(tags, 0x3001001f, fxModified)
		switch collection {
		case kindCalendar:
			return append(tags, 0x8208001f, 0x00600040, 0x820d0040, 0x00610040, 0x820e0040, 0x82050003, 0x8215000b)
		case kindContacts:
			return append(tags, 0x3a06001f, 0x3a11001f, 0x3a44001f, 0x3a16001f, 0x3a17001f, 0x3a08001f, 0x3a09001f, 0x3a1c001f, 0x8005001f, 0x8080001f, 0x3003001f, 0x39fe001f, 0x8083001f, 0x8093001f, 0x3002001f, 0x8082001f)
		case kindTasks:
			return append(tags, mapiTaskPropertyTags[:]...)
		case kindNotes:
			return append(tags, 0x8b000003)
		}
		return tags
	}
	return nil
}

// MS-OXCTABL 3.2.5.13. Enumerate the schema independently of SetColumns,
// restrictions and cursor position. User-defined tags belong to this folder.
func (b *mapiROPBatch) queryColumnsAll(ctx context.Context, index int, table mapiObject, budget int) ([]byte, uint32) {
	fail := func(code uint32) ([]byte, uint32) { return mapiROPResult(ropQueryColumnsAll, index, code), 0 }
	if table.kind == 0 {
		return fail(mapiInvalidObject)
	}
	if !table.kind.isTable() {
		return fail(mapiNotSupported)
	}
	folder := b.tree.folders[table.folder]
	if !b.folderAllowed(ctx, folder) {
		return fail(mapiAccessDenied)
	}
	var tags []uint32
	switch table.kind {
	case mapiHierarchyObject:
		tags = mapiRowColumns(mapiFolderObject, folder.kind)
	case mapiRulesTableObject:
		tags = mapiRowColumns(mapiRuleObject, folder.kind)
	case mapiPermissionsTableObject:
		tags = mapiRowColumns(mapiPermissionObject, folder.kind)
	case mapiAttachmentTableObject:
		tags = mapiRowColumns(mapiAttachmentObject, folder.kind)
	case mapiContentsObject:
		switch {
		case table.faiTable || b.tree.privateContents(folder.fid):
			tags = mapiRowColumns(mapiAssociatedObject, folder.kind)
			if !table.empty {
				rows, ok := b.associatedRows(ctx, table)
				if !ok {
					return fail(mapiCallFailed)
				}
				seen := map[uint32]bool{}
				for _, row := range rows {
					for tag := range row.associated.values {
						if !seen[tag] {
							seen[tag] = true
							if 8+4*len(seen) > budget {
								return nil, mapiBufferSmall
							}
							tags = append(tags, tag)
						}
					}
				}
			}
		case folder.kind == kindMail:
			tags = mapiRowColumns(mapiMessageObject, kindMail)
			// Bodies and attachment detection require an open message.
			tags = slices.DeleteFunc(tags, func(t uint32) bool { return t == 0x1000001f || t == 0x10130102 || t == 0x0e1b000b })
		default:
			tags = mapiRowColumns(mapiPIMObject, folder.kind)
		}
		if table.categories != nil {
			tags = append(tags, 0x36020003, 0x36030003)
		}
	}
	slices.Sort(tags)
	tags = slices.Compact(tags)
	if len(tags) > 0xffff || 8+4*len(tags) > budget {
		return nil, mapiBufferSmall
	}
	out := binary.LittleEndian.AppendUint16(mapiROPResult(ropQueryColumnsAll, index, 0), uint16(len(tags)))
	for _, tag := range tags {
		out = binary.LittleEndian.AppendUint32(out, tag)
	}
	return out, 0
}
