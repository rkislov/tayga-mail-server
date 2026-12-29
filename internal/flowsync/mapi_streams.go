// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"context"
	"encoding/binary"
	"fmt"
)

func (b *mapiROPBatch) currentContent(ctx context.Context, object mapiObject) *messageContent {
	if object.message == nil {
		return nil
	}
	id := object.message.ID
	if b.bodyID == id {
		return b.body
	}
	// Each read is already limited by readBody. Bound the total decoding work
	// in a chained request and keep only the latest MIME data in that request.
	if b.bodyReads >= 8 {
		return nil
	}
	b.bodyReads++
	b.bodyID, b.body = id, nil
	b.bodyText, b.bodyHTML = nil, nil
	if !b.folderAllowed(ctx, b.tree.folders[object.folder]) {
		return nil
	}
	message, err := b.store.GetMessageByID(ctx, id)
	if err == nil && message.MailboxID == b.tree.folders[object.folder].mailbox {
		b.body = b.readBody(message)
	}
	return b.body
}

func (b *mapiROPBatch) openAttachment(ctx context.Context, r *mapiReader, op byte, object mapiObject) []byte {
	output, flags := int(r.number(1)), r.number(1)
	var part int
	if op == ropOpenAttachment {
		part = int(r.number(4))
	}
	if object.kind != mapiMessageObject {
		return mapiROPResult(op, output, mapiInvalidObject)
	}
	content := b.currentContent(ctx, object)
	if content == nil {
		return mapiROPResult(op, output, mapiNotFound)
	}
	if op == ropOpenAttachment {
		if flags != 0 && flags != 3 {
			return mapiROPResult(op, output, mapiAccessDenied)
		}
		if part < 0 || part >= len(content.Attachments) {
			return mapiROPResult(op, output, mapiNotFound)
		}
		object.kind, object.part = mapiAttachmentObject, part
	} else {
		object.kind = mapiAttachmentTableObject
	}
	return mapiROPResult(op, output, b.addHandle(output, object))
}

func (b *mapiROPBatch) attachmentProperty(ctx context.Context, object mapiObject, tag uint32) []byte {
	part := mapiAttachmentAt(b.currentContent(ctx, object), object.part)
	return mapiFileProperty(part, object.part, tag)
}

func mapiFileProperty(part *messageAttachment, index int, tag uint32) []byte {
	if part == nil {
		return nil
	}
	switch tag {
	case 0x0e210003: // PidTagAttachNumber
		return mapiWords(uint32(index))
	case 0x0e200003: // PidTagAttachSize
		return mapiWords(uint32(len(part.Data)))
	case 0x37050003: // PidTagAttachMethod
		return mapiWords(1) // afByValue
	case 0x37010102: // PidTagAttachDataBinary
		if len(part.Data) <= 12<<10 {
			return mapiBinaryProperty(part.Data)
		}
	case 0x37140003: // PidTagAttachFlags
		if part.Inline {
			return mapiWords(4)
		}
		return mapiWords(0)
	}
	kind := uint16(tag)
	switch tag >> 16 {
	case 0x3001, 0x3704, 0x3707: // Display name and file names.
		return mapiTextProperty(kind, part.Name)
	case 0x370e:
		return mapiTextProperty(kind, part.ContentType)
	case 0x3712:
		return mapiTextProperty(kind, part.ContentID)
	case 0x3713:
		return mapiTextProperty(kind, part.ContentLocation)
	}
	return nil
}

func mapiAttachmentAt(content *messageContent, part int) *messageAttachment {
	if content == nil || part < 0 || part >= len(content.Attachments) {
		return nil
	}
	return &content.Attachments[part]
}

func (b *mapiROPBatch) openStream(ctx context.Context, r *mapiReader, handle uint32, object mapiObject) []byte {
	output, tag, mode := int(r.number(1)), uint32(r.number(4)), r.number(1)
	if object.kind == mapiDraftObject || object.kind == mapiOutAttachmentObject || object.kind == mapiAssociatedObject {
		result := b.openDraftStream(handle, output, tag, mode, object)
		if object.kind == mapiAssociatedObject && !r.bad {
			if trace := traceRequestFromContext(ctx); trace != nil && len(trace.MAPIViewStreams) < 8 {
				trace.MAPIViewStreams = append(trace.MAPIViewStreams, fmt.Sprintf("0x%08x:mode=%d:0x%08x", tag, mode, binary.LittleEndian.Uint32(result[2:])))
			}
		}
		return result
	}
	if object.kind == mapiPIMObject {
		if mode != 0 {
			return mapiROPResult(ropOpenStream, output, mapiAccessDenied)
		}
		object.kind, object.tag, object.position = mapiStreamObject, tag, 0
		data, ok := b.streamValue(ctx, object)
		if !ok {
			return mapiROPResult(ropOpenStream, output, mapiNotFound)
		}
		status := b.addHandle(output, object)
		out := mapiROPResult(ropOpenStream, output, status)
		if status == 0 {
			out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
		}
		return out
	}
	if object.kind != mapiMessageObject && object.kind != mapiAttachmentObject {
		return mapiROPResult(ropOpenStream, output, mapiInvalidObject)
	}
	if mode != 0 {
		return mapiROPResult(ropOpenStream, output, mapiAccessDenied)
	}
	if object.kind == mapiAttachmentObject && tag != 0x37010102 ||
		object.kind == mapiMessageObject && tag != 0x1000001f && tag != 0x10130102 {
		return mapiROPResult(ropOpenStream, output, mapiNotFound)
	}
	object.kind, object.tag, object.position = mapiStreamObject, tag, 0
	data, ok := b.streamValue(ctx, object)
	if !ok {
		return mapiROPResult(ropOpenStream, output, mapiNotFound)
	}
	status := b.addHandle(output, object)
	out := mapiROPResult(ropOpenStream, output, status)
	if status == 0 {
		out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	}
	return out
}

func (b *mapiROPBatch) streamValue(ctx context.Context, object mapiObject) ([]byte, bool) {
	if object.pimID != "" {
		item := b.loadPIM(ctx, b.tree.folders[object.folder], object.pimID)
		if item != nil {
			switch object.tag {
			case 0x1000001f:
				return mapiUnicode(nil, item.text), true
			case 0x10130102:
				return []byte(item.html), item.html != ""
			}
		}
		return nil, false
	}
	if object.stream != nil {
		if b.handles[object.stream.parent].kind == 0 {
			return nil, false
		}
		return object.stream.data, true
	}
	content := b.currentContent(ctx, object)
	if content == nil {
		return nil, false
	}
	switch object.tag {
	case 0x37010102:
		if part := mapiAttachmentAt(content, object.part); part != nil {
			return part.Data, true
		}
	case 0x1000001f:
		if b.bodyText == nil {
			b.bodyText = mapiUnicode(nil, content.Text)
		}
		return b.bodyText, true
	case 0x10130102:
		if b.bodyHTML == nil && content.HTML != "" {
			b.bodyHTML = []byte(content.HTML)
		}
		return b.bodyHTML, b.bodyHTML != nil
	}
	return nil, false
}

func (b *mapiROPBatch) readStream(ctx context.Context, r *mapiReader, handle uint32, index int, object mapiObject, budget int) ([]byte, uint32) {
	count := r.number(2)
	if count == 0xbabe {
		count = r.number(4)
		if count > 0x80000000 {
			return nil, mapiBadROP
		}
	}
	if object.kind != mapiStreamObject {
		return append(mapiROPResult(ropReadStream, index, mapiInvalidObject), 0, 0), 0
	}
	value, ok := b.streamValue(ctx, object)
	if !ok {
		return append(mapiROPResult(ropReadStream, index, mapiNotFound), 0, 0), 0
	}
	const header = 8
	// Truncation by another clone does not move this cursor.
	available := int(min(count, uint64(max(0, len(value)-object.position))))
	if budget < header || budget == header && available != 0 {
		return nil, mapiBufferSmall
	}
	length := min(available, budget-header)
	if code := b.checkReadRegion(object, length, count); code != 0 {
		return append(mapiROPResult(ropReadStream, index, code), 0, 0), 0
	}
	out := binary.LittleEndian.AppendUint16(mapiROPResult(ropReadStream, index, 0), uint16(length))
	if length > 0 {
		out = append(out, value[object.position:object.position+length]...)
	}
	object.position += length
	b.handles[handle] = object
	return out, 0
}

// MS-OXCPRPT 3.2.5.16 and 3.2.5.18. Check the signed displacement
// before adding it. A rejected request must leave the cursor unchanged.
func (b *mapiROPBatch) streamPosition(ctx context.Context, r *mapiReader, op byte, handle uint32, index int, o mapiObject) []byte {
	const (
		seekError     = 0x80030019
		invalidOrigin = 0x80030057
	)
	var origin uint64
	var delta int64
	if op == ropSeekStream {
		origin, delta = r.number(1), int64(r.number(8))
	}
	if o.kind != mapiStreamObject {
		return mapiROPResult(op, index, mapiInvalidObject)
	}
	value, ok := b.streamValue(ctx, o)
	if !ok {
		return mapiROPResult(op, index, mapiNotFound)
	}
	out := mapiROPResult(op, index, 0)
	if op == ropGetStreamSize {
		return binary.LittleEndian.AppendUint32(out, uint32(len(value)))
	}
	var base int64
	switch origin {
	case 0:
	case 1:
		base = int64(o.position)
	case 2:
		base = int64(len(value))
	default:
		return mapiROPResult(op, index, invalidOrigin)
	}
	if delta < -base || delta > 1<<31-base {
		return mapiROPResult(op, index, seekError)
	}
	pos := uint64(base + delta)
	if pos > uint64(len(value)) && !(origin == 1 && delta == 0) {
		// Growing the stream is a write, subject to the same parent and
		// allocation limits as SetStreamSize. Read-only data cannot grow.
		if o.stream == nil || !o.stream.writable || !b.streamWritable(o.stream.parent, b.handles[o.stream.parent]) {
			return mapiROPResult(op, index, mapiAccessDenied)
		}
		if code := b.checkWriteRegion(o, uint64(len(value)), pos); code != 0 {
			return mapiROPResult(op, index, code)
		}
		if !b.fitsStream(handle, o, pos) {
			return mapiROPResult(op, index, mapiOutOfMemory)
		}
		next := *o.stream
		next.data = make([]byte, int(pos))
		copy(next.data, value)
		next.dirty = true
		o.stream = &next
	}
	o.position = int(pos)
	b.replaceStream(handle, o)
	return binary.LittleEndian.AppendUint64(out, pos)
}
