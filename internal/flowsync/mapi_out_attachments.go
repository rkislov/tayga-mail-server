// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"encoding/binary"
	"maps"
	"mime"
	"strings"
)

type mapiOutAttachment struct {
	file  messageAttachment
	dirty bool
}

func (a *mapiOutAttachment) size() int {
	return len(a.file.Name) + len(a.file.ContentType) + len(a.file.ContentID) + len(a.file.Data)
}

func (b *mapiROPBatch) attachmentWritable(object mapiObject) bool {
	return object.outAttachment != nil && b.draftWritable(object.attachmentParent, b.handles[object.attachmentParent])
}

func (b *mapiROPBatch) hasUncommittedAttachments(parent uint32) bool {
	for _, object := range b.handles {
		if object.outAttachment != nil && object.attachmentParent == parent && object.outAttachment.dirty {
			return true
		}
	}
	return false
}

func (b *mapiROPBatch) createDraftAttachment(r *mapiReader, handle uint32, object mapiObject) []byte {
	output := int(r.number(1))
	if !b.draftWritable(handle, object) {
		return mapiROPResult(ropCreateAttachment, output, mapiAccessDenied)
	}
	if object.draft.nextAttachment >= 32 {
		return mapiROPResult(ropCreateAttachment, output, mapiOutOfMemory)
	}
	part := object.draft.nextAttachment
	status := b.addHandle(output, mapiObject{kind: mapiOutAttachmentObject, logon: object.logon, folder: object.folder,
		attachmentParent: handle, part: part, outAttachment: &mapiOutAttachment{dirty: true}})
	out := mapiROPResult(ropCreateAttachment, output, status)
	if status == 0 {
		draft := *object.draft
		draft.nextAttachment++
		object.draft = &draft
		b.handles[handle] = object
		out = binary.LittleEndian.AppendUint32(out, uint32(part))
	}
	return out
}

func (b *mapiROPBatch) openDraftAttachment(r *mapiReader, op byte, handle uint32, draft mapiObject) []byte {
	output, mode := int(r.number(1)), r.number(1)
	if op == ropGetAttachmentTable {
		status := b.addHandle(output, mapiObject{kind: mapiAttachmentTableObject, logon: draft.logon, folder: draft.folder, attachmentParent: handle})
		return mapiROPResult(op, output, status)
	}
	part := int(r.number(4))
	file, found := draft.draft.attachments[part]
	if !found {
		return mapiROPResult(op, output, mapiNotFound)
	}
	if mode != 0 && mode != 1 && mode != 3 || mode == 1 && !b.draftWritable(handle, draft) {
		return mapiROPResult(op, output, mapiAccessDenied)
	}
	attachment := mapiObject{kind: mapiOutAttachmentObject, logon: draft.logon, folder: draft.folder, part: part,
		attachmentParent: handle, outAttachment: &mapiOutAttachment{file: file}, empty: mode == 0}
	if len(file.Data)+b.draftMemory(0) > mapiMaxDraftBytes {
		return mapiROPResult(op, output, mapiOutOfMemory)
	}
	return mapiROPResult(op, output, b.addHandle(output, attachment))
}

func (b *mapiROPBatch) setOutAttachmentProperties(r *mapiReader, handle uint32, index int, object mapiObject) []byte {
	block := mapiReader{data: r.take(int(r.number(2)))}
	if object.empty || !b.attachmentWritable(object) {
		return mapiROPResult(ropSetProperties, index, mapiAccessDenied)
	}
	count := int(block.number(2))
	if count > mapiMaxColumns || count > len(block.data)/4 {
		return mapiROPResult(ropSetProperties, index, mapiBadROP)
	}
	next := *object.outAttachment
	for range count {
		tag := uint32(block.number(4))
		value := mapiReadDraftValue(&block, uint16(tag), 1252)
		if block.bad {
			return mapiROPResult(ropSetProperties, index, mapiNotSupported)
		}
		switch tag {
		case 0x37050003:
			if binary.LittleEndian.Uint32(value.raw) != 1 {
				return mapiROPResult(ropSetProperties, index, mapiNotSupported)
			}
		case 0x37010102:
			next.file.Data = bytes.Clone(value.raw)
		case 0x3703001e, 0x3703001f, 0x370b0003, 0x0e200003, 0x37140003:
			// Extension, rendering position, size and flags are derived.
		default:
			switch tag >> 16 {
			case 0x3707, 0x3704, 0x3001:
				if len(value.text) > 1024 || strings.ContainsAny(value.text, "\r\n\x00") {
					return mapiROPResult(ropSetProperties, index, mapiNotSupported)
				}
				if tag>>16 == 0x3707 || next.file.Name == "" {
					next.file.Name = value.text
				}
			case 0x370e:
				media, _, err := mime.ParseMediaType(value.text)
				if err != nil || !strings.ContainsRune(media, '/') || strings.HasPrefix(media, "multipart/") || strings.HasPrefix(media, "message/") {
					return mapiROPResult(ropSetProperties, index, mapiNotSupported)
				}
				next.file.ContentType = media
			default:
				return mapiROPResult(ropSetProperties, index, mapiNotSupported)
			}
		}
	}
	if block.bad || len(block.data) != 0 {
		return mapiROPResult(ropSetProperties, index, mapiBadROP)
	}
	if next.size()+b.draftMemory(handle) > mapiMaxDraftBytes {
		return mapiROPResult(ropSetProperties, index, mapiOutOfMemory)
	}
	next.dirty = true
	object.outAttachment = &next
	b.handles[handle] = object
	return append(mapiROPResult(ropSetProperties, index, 0), 0, 0)
}

func (b *mapiROPBatch) saveDraftAttachment(r *mapiReader, logon byte, response int) []byte {
	input := int(r.number(1))
	r.take(1)
	if input >= len(b.indices)/4 {
		r.bad = true
		return nil
	}
	handle := binary.LittleEndian.Uint32(b.indices[input*4:])
	object := b.handles[handle]
	if object.logon != logon || object.empty || !b.attachmentWritable(object) || b.hasUncommittedDraftStream(handle) {
		return mapiROPResult(ropSaveChangesAttachment, response, mapiAccessDenied)
	}
	parent := b.handles[object.attachmentParent]
	draft := *parent.draft
	draft.attachments = make(map[int]messageAttachment, len(parent.draft.attachments)+1)
	maps.Copy(draft.attachments, parent.draft.attachments)
	file := object.outAttachment.file
	if file.Name == "" {
		file.Name = "attachment"
	}
	if file.ContentType == "" {
		file.ContentType = "application/octet-stream"
	}
	draft.attachments[object.part] = file
	next := mapiOutAttachment{file: file}
	// The draft and attachment handle will share the same immutable bytes.
	// Count both references as a worst case until the attachment is released.
	if !b.fitsDraft(object.attachmentParent, &draft) {
		return mapiROPResult(ropSaveChangesAttachment, response, mapiOutOfMemory)
	}
	parent.draft = &draft
	b.handles[object.attachmentParent] = parent
	object.outAttachment = &next
	b.handles[handle] = object
	return mapiROPResult(ropSaveChangesAttachment, response, 0)
}

func (b *mapiROPBatch) removeDraftAttachment(r *mapiReader, handle uint32, index int, object mapiObject) []byte {
	part := int(r.number(4))
	if !b.draftWritable(handle, object) {
		return mapiROPResult(ropDeleteAttachment, index, mapiAccessDenied)
	}
	if _, ok := object.draft.attachments[part]; !ok {
		return mapiROPResult(ropDeleteAttachment, index, mapiNotFound)
	}
	next := *object.draft
	next.attachments = maps.Clone(next.attachments)
	delete(next.attachments, part)
	object.draft = &next
	b.handles[handle] = object
	for id, attachment := range b.handles {
		if attachment.outAttachment != nil && attachment.attachmentParent == handle && attachment.part == part {
			delete(b.handles, id)
		}
	}
	return mapiROPResult(ropDeleteAttachment, index, 0)
}
