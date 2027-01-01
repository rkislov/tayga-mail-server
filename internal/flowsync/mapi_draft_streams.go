// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"encoding/binary"
	"strings"
	"unicode/utf16"
)

type mapiDraftStream struct {
	parent   uint32
	data     []byte
	writable bool
	dirty    bool
}

func (b *mapiROPBatch) openDraftStream(parent uint32, output int, tag uint32, mode uint64, object mapiObject) []byte {
	isAttachment := object.kind == mapiOutAttachmentObject
	if object.kind == mapiAssociatedObject {
		switch uint16(tag) {
		case 0x0102, 0x001e, 0x001f:
		default:
			return mapiROPResult(ropOpenStream, output, mapiNotSupported)
		}
		if mode != 0 && !associatedWritableTag(tag) {
			return mapiROPResult(ropOpenStream, output, mapiAccessDenied)
		}
	} else if isAttachment && tag != 0x37010102 || !isAttachment && tag != 0x1000001f && tag != 0x10130102 {
		return mapiROPResult(ropOpenStream, output, mapiNotFound)
	}
	if mode > 2 || mode != 0 && !b.streamWritable(parent, object) {
		return mapiROPResult(ropOpenStream, output, mapiAccessDenied)
	}
	if mode != 0 {
		for _, handle := range b.handles {
			if handle.stream != nil && handle.stream.parent == parent && handle.tag == tag && handle.stream.writable {
				return mapiROPResult(ropOpenStream, output, mapiAccessDenied)
			}
		}
	}
	var data []byte
	if mode != 2 {
		var code uint32
		data, code = draftStreamData(object, tag)
		if code != 0 && (mode == 0 || code != mapiNotFound) {
			return mapiROPResult(ropOpenStream, output, code)
		}
	}
	if len(data)+b.draftMemory(0) > mapiMaxDraftBytes {
		return mapiROPResult(ropOpenStream, output, mapiOutOfMemory)
	}
	stream := &mapiDraftStream{parent: parent, data: data, writable: mode != 0, dirty: mode == 2}
	status := b.addHandle(output, mapiObject{kind: mapiStreamObject, logon: object.logon, folder: object.folder, tag: tag, stream: stream})
	out := mapiROPResult(ropOpenStream, output, status)
	if status == 0 {
		out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	}
	return out
}

func draftStreamData(object mapiObject, tag uint32) ([]byte, uint32) {
	var data []byte
	if object.kind == 0 {
		return nil, mapiInvalidObject
	}
	if object.kind == mapiAssociatedObject {
		data = object.associated.property(tag)
		if data == nil {
			return nil, mapiNotFound
		}
		if uint16(tag) == 0x0102 {
			if len(data) < 2 || int(binary.LittleEndian.Uint16(data)) != len(data)-2 {
				return nil, mapiBadROP
			}
			data = data[2:]
		}
	} else {
		switch tag {
		case 0x1000001f:
			data = mapiUnicode(nil, object.draft.text)
		case 0x10130102:
			data = []byte(object.draft.html)
		case 0x37010102:
			data = object.outAttachment.file.Data
		}
	}
	return data, 0
}

func (b *mapiROPBatch) streamWritable(handle uint32, object mapiObject) bool {
	if object.kind == mapiAssociatedObject {
		return object.associated != nil && !object.associated.readOnly && object.imported != nil && b.pendingSaves[object.imported] == nil
	}
	if object.kind == mapiOutAttachmentObject {
		return !object.empty && b.attachmentWritable(object)
	}
	return b.draftWritable(handle, object)
}

func (b *mapiROPBatch) hasUncommittedDraftStream(parent uint32) bool {
	for _, o := range b.handles {
		if o.destination != nil && o.destination.parent == parent && len(o.destination.pending) > 0 {
			return true
		}
	}
	for _, handle := range b.handles {
		if handle.stream != nil && handle.stream.parent == parent && handle.stream.dirty {
			return true
		}
	}
	return false
}

func (b *mapiROPBatch) fitsStream(handle uint32, o mapiObject, size uint64) bool {
	if size > uint64(max(0, mapiMaxDraftBytes-b.draftMemory(handle))) {
		return false
	}
	return b.handles[o.stream.parent].kind != mapiAssociatedObject || uint16(o.tag) != 0x0102 || size <= 65535
}

// Include the original tail, even after SetStreamSize or Create truncated
// the private stream before another session took a lock.
func streamCommitEnd(parent, o mapiObject) uint64 {
	old, _ := draftStreamData(parent, o.tag)
	return uint64(max(len(old), len(o.stream.data)))
}

// MS-OXOCFG 3.1.4.2 closes the settings stream before saving the FAI
// message. At this point the released handle has already been removed.
func (b *mapiROPBatch) releaseFAIStream(o mapiObject) {
	s := o.stream
	if s == nil || !s.writable || !s.dirty {
		return
	}
	parent := b.handles[s.parent]
	if parent.kind != mapiAssociatedObject || parent.associated == nil || parent.associated.normal || parent.associated.streamErr != 0 {
		return
	}
	for _, peer := range b.handles {
		if peer.stream == s {
			return // A clone can still modify the shared buffer.
		}
	}
	var edit *associatedEdit
	status := uint32(mapiAccessDenied)
	if b.streamWritable(s.parent, parent) {
		status = b.checkWriteRegion(o, 0, streamCommitEnd(parent, o))
		if status == 0 {
			edit, status = b.commitAssociatedStream(s.parent, parent.associated, o.tag, s.data)
		}
	}
	if status != 0 {
		// Release has no response. Surface the failure at SaveChangesMessage
		// without mutating the session's pre-Execute snapshot.
		failed := *parent.associated
		failed.streamErr = status
		edit = &failed
	}
	parent.associated = edit
	b.handles[s.parent] = parent
}

func (b *mapiROPBatch) editDraftStream(r *mapiReader, op byte, handle uint32, index int, object mapiObject) []byte {
	var data []byte
	var size uint64
	switch op {
	case ropWriteStream, ropWriteAndCommitStream:
		data = r.take(int(r.number(2)))
	case ropSetStreamSize:
		size = r.number(8)
	}
	if r.bad {
		return mapiDraftStreamResult(op, index, mapiBadROP, 0)
	}
	if object.stream == nil || !object.stream.writable {
		return mapiDraftStreamResult(op, index, mapiAccessDenied, 0)
	}
	parent := object.stream.parent
	draft := b.handles[parent]
	if !b.streamWritable(parent, draft) {
		return mapiDraftStreamResult(op, index, mapiAccessDenied, 0)
	}
	lo, hi := uint64(min(object.position, len(object.stream.data))), uint64(object.position+len(data))
	if op == ropSetStreamSize {
		lo, hi = min(size, uint64(len(object.stream.data))), max(size, uint64(len(object.stream.data)))
	}
	if op == ropCommitStream || op == ropWriteAndCommitStream {
		lo, hi = 0, streamCommitEnd(draft, object)
		if op == ropWriteAndCommitStream {
			hi = max(hi, uint64(object.position+len(data)))
		}
	}
	if code := b.checkWriteRegion(object, lo, hi); code != 0 {
		return mapiDraftStreamResult(op, index, code, 0)
	}
	next := *object.stream
	// MS-OXCPRPT 3.2.5.23. Keep the write and seek pointer local until
	// the commit succeeds, even when validation of the property fails.
	if op != ropCommitStream {
		if op != ropSetStreamSize {
			size = uint64(max(object.position+len(data), len(next.data)))
		}
		if !b.fitsStream(handle, object, size) {
			return mapiDraftStreamResult(op, index, mapiOutOfMemory, 0)
		}
		resized := make([]byte, int(size))
		copy(resized, next.data)
		if op != ropSetStreamSize {
			copy(resized[object.position:], data)
			object.position += len(data)
		} else {
			object.position = min(object.position, len(resized))
		}
		next.data, next.dirty = resized, true
	}
	if op == ropCommitStream || op == ropWriteAndCommitStream {
		if draft.kind == mapiAssociatedObject {
			edit, status := b.commitAssociatedStream(parent, draft.associated, object.tag, next.data)
			if status != 0 {
				return mapiDraftStreamResult(op, index, status, 0)
			}
			draft.associated = edit
		} else if draft.kind == mapiOutAttachmentObject {
			attachment := *draft.outAttachment
			attachment.file.Data, attachment.dirty = next.data, true
			if attachment.size()+b.draftMemory(parent) > mapiMaxDraftBytes {
				return mapiDraftStreamResult(op, index, mapiOutOfMemory, 0)
			}
			draft.outAttachment = &attachment
		} else {
			value, status := b.commitBodyStream(parent, draft, object.tag, next.data)
			if status != 0 {
				return mapiDraftStreamResult(op, index, status, 0)
			}
			draft.draft = value
		}
		// WriteAndCommit can grow both the property and its stream. The
		// property checks above accounted for the old stream size.
		if len(next.data) > len(object.stream.data) {
			var propertyBytes int
			switch draft.kind {
			case mapiAssociatedObject:
				propertyBytes = draft.associated.size()
			case mapiOutAttachmentObject:
				propertyBytes = draft.outAttachment.size()
			default:
				propertyBytes = draft.draft.size()
			}
			if propertyBytes+b.draftMemory(parent)+len(next.data)-len(object.stream.data) > mapiMaxDraftBytes {
				return mapiDraftStreamResult(op, index, mapiOutOfMemory, 0)
			}
		}
		b.handles[parent] = draft
		next.dirty = false
	}
	object.stream = &next
	b.replaceStream(handle, object)
	return mapiDraftStreamResult(op, index, 0, len(data))
}

func (b *mapiROPBatch) commitBodyStream(parent uint32, draft mapiObject, tag uint32, data []byte) (*mapiDraft, uint32) {
	value := *draft.draft
	if tag == 0x1000001f {
		if len(data)%2 != 0 {
			return nil, mapiBadROP
		}
		units := make([]uint16, 0, len(data)/2)
		for i := 0; i < len(data); i += 2 {
			unit := binary.LittleEndian.Uint16(data[i:])
			if unit == 0 {
				break
			}
			units = append(units, unit)
		}
		value.text = string(utf16.Decode(units))
	} else {
		value.html = strings.ToValidUTF8(string(data), "\ufffd")
	}
	if !b.fitsDraft(parent, &value) {
		return nil, mapiOutOfMemory
	}
	return &value, 0
}

func mapiDraftStreamResult(op byte, index int, status uint32, count int) []byte {
	out := mapiROPResult(op, index, status)
	if op == ropWriteStream || op == ropWriteAndCommitStream {
		out = binary.LittleEndian.AppendUint16(out, uint16(count))
	}
	return out
}
