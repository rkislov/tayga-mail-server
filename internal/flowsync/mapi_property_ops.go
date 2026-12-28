// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"encoding/binary"
	"maps"
	"slices"
)

func (c *mapiCall) mutateProperties(op byte, index int, h uint32, o mapiObject, r *mapiReader) []byte {
	var out []byte
	switch {
	case op == ropDeleteProperties:
		out = c.deleteAssociatedProperties(c.ctx, r, h, index, o)
	case o.kind == mapiAssociatedObject:
		out = c.setAssociated(r, h, index, o)
	case o.kind == mapiFolderObject || o.kind == mapiLogonObject:
		out = c.setFolderProperties(c.ctx, r, index, o)
	case o.kind == mapiPIMObject:
		out = c.setPIMProperties(c.ctx, r, h, index, o)
	case o.kind == mapiOutAttachmentObject:
		out = c.setOutAttachmentProperties(r, h, index, o)
	case o.kind == mapiDraftObject:
		out = c.setDraftProperties(r, h, index, o)
	default:
		r.take(int(r.number(2)))
		return c.result(mapiInvalidObject)
	}
	out[0] = c.op
	return out
}

func (c *mapiCall) propertyOperation() []byte {
	r, o := c.r, c.object
	switch c.op {
	case ropSetPropertiesNoReplicate:
		return c.mutateProperties(ropSetProperties, c.index, c.handle, o, r)
	case ropDeletePropertiesNoReplicate:
		return c.mutateProperties(ropDeleteProperties, c.index, c.handle, o, r)
	}
	dest := int(r.number(1))
	r.number(1)
	children := c.op == ropCopyTo && r.number(1) != 0
	flags := r.number(1)
	tags := mapiReadTags(r, int(r.number(2)))
	if r.bad || flags&^3 != 0 {
		return c.result(mapiInvalidParameter)
	}
	if o.kind == 0 {
		return c.result(mapiInvalidObject)
	}
	dh, d := c.target(dest)
	if d.kind == 0 {
		return c.badDestination(dest, false)
	}
	if dh == c.handle {
		return c.result(0x504)
	}
	if !c.folderAllowed(c.ctx, c.tree.folders[o.folder]) || !c.folderAllowed(c.ctx, c.tree.folders[d.folder]) {
		return c.result(mapiAccessDenied)
	}
	switch d.kind {
	case mapiDraftObject, mapiAssociatedObject, mapiOutAttachmentObject, mapiFolderObject:
	default:
		return c.result(mapiNotSupported)
	}
	if d.kind != o.kind && !(d.kind == mapiDraftObject && o.kind == mapiMessageObject) {
		return c.result(mapiNotSupported)
	}
	if flags&1 != 0 && o.kind != mapiAssociatedObject {
		return c.result(mapiNotSupported)
	}
	if flags&1 != 0 && !c.streamWritable(c.handle, o) {
		return c.result(mapiAccessDenied)
	}
	if c.op == ropCopyTo {
		excluded := tags
		tags = nil
		switch o.kind {
		case mapiAssociatedObject:
			tags = slices.Sorted(maps.Keys(o.associated.values))
		case mapiDraftObject, mapiMessageObject:
			tags = []uint32{0x0037001f, 0x1000001f, 0x10130102}
		case mapiFolderObject:
			if children {
				return c.result(mapiNotSupported)
			}
			for _, tag := range propertyCandidates(o) {
				if c.folderPropertyWritable(c.tree.folders[o.folder], tag) {
					tags = append(tags, tag)
				}
			}
		case mapiOutAttachmentObject:
			tags = []uint32{0x3707001f, 0x370e001f, 0x37010102}
		default:
			return c.result(mapiNotSupported)
		}
		tags = slices.DeleteFunc(tags, func(tag uint32) bool {
			return slices.ContainsFunc(excluded, func(e uint32) bool { return e>>16 == tag>>16 })
		})
	}
	if children && o.kind == mapiMessageObject {
		return c.result(mapiNotSupported)
	}
	var selected []uint32
	var positions []uint16
	block := []byte{0, 0}
	for i, tag := range tags {
		if flags&2 != 0 && c.property(c.ctx, d, tag) != nil {
			continue
		}
		var v []byte
		if o.kind == mapiAssociatedObject {
			if !associatedWritableTag(tag) {
				continue
			}
			v = o.associated.values[tag]
		} else {
			v = c.property(c.ctx, o, tag)
		}
		if v == nil {
			continue
		}
		block = binary.LittleEndian.AppendUint32(block, tag)
		block = append(block, v...)
		if len(block) > 65535 {
			return c.result(mapiOutOfMemory)
		}
		selected = append(selected, tag)
		positions = append(positions, uint16(i))
	}
	binary.LittleEndian.PutUint16(block, uint16(len(selected)))
	req := mapiReader{data: append(binary.LittleEndian.AppendUint16(nil, uint16(len(block))), block...)}
	out := c.mutateProperties(ropSetProperties, dest, dh, d, &req)
	out[1] = byte(c.index)
	if len(out) < 8 || req.bad {
		return out
	}
	for i := 8; i+10 <= len(out); i += 10 {
		pos := int(binary.LittleEndian.Uint16(out[i:]))
		if pos < len(positions) {
			binary.LittleEndian.PutUint16(out[i:], positions[pos])
		}
	}
	if children && o.kind == mapiDraftObject {
		dst := c.handles[dh]
		next := *dst.draft
		if flags&2 == 0 || len(next.recipients) == 0 {
			next.recipients = maps.Clone(o.draft.recipients)
		}
		if flags&2 == 0 || len(next.attachments) == 0 {
			next.attachments = maps.Clone(o.draft.attachments)
			next.nextAttachment = o.draft.nextAttachment
		}
		if !c.fitsDraft(dh, &next) {
			c.handles[dh] = d
			return c.result(mapiOutOfMemory)
		}
		dst.draft = &next
		c.handles[dh] = dst
	}
	if flags&1 != 0 && len(out) == 8 {
		next := *o.associated
		next.values = maps.Clone(next.values)
		for _, tag := range selected {
			delete(next.values, tag)
		}
		o.associated = &next
		c.handles[c.handle] = o
	}
	return out
}
