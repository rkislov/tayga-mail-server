// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"encoding/binary"
	"maps"
	"slices"
	"strings"
)

func (c *mapiCall) attachmentOperation() []byte {
	o, r := c.object, c.r
	if c.op == ropGetValidAttachments {
		var parts []int
		switch o.kind {
		case mapiDraftObject:
			if o.draft == nil {
				return c.result(mapiInvalidObject)
			}
			parts = slices.Sorted(maps.Keys(o.draft.attachments))
		case mapiMessageObject:
			content := c.currentContent(c.ctx, o)
			if content == nil {
				return c.result(mapiNotFound)
			}
			for i := range content.Attachments {
				parts = append(parts, i)
			}
		case mapiAssociatedObject:
		default:
			return c.result(mapiInvalidObject)
		}
		out := binary.LittleEndian.AppendUint16(c.result(0), uint16(len(parts)))
		for _, i := range parts {
			out = binary.LittleEndian.AppendUint32(out, uint32(i))
		}
		return out
	}
	c.index = int(r.number(1))
	page, mode := uint16(r.number(2)), r.number(1)
	if r.bad {
		return c.result(mapiBadROP)
	}
	var file messageAttachment
	switch o.kind {
	case mapiAttachmentObject:
		body := c.currentContent(c.ctx, o)
		if body == nil || o.part < 0 || o.part >= len(body.Attachments) {
			return c.result(mapiNotFound)
		}
		file = body.Attachments[o.part]
	case mapiOutAttachmentObject:
		if o.outAttachment == nil {
			return c.result(mapiInvalidObject)
		}
		file = o.outAttachment.file
	default:
		return c.result(mapiInvalidObject)
	}
	if mode != 0 {
		return c.result(mapiAccessDenied)
	}
	if page != 0 && page != 1252 && page != 65001 && page != 0x0fff && page != 0xffff {
		return c.result(0x3ef)
	}
	if !strings.EqualFold(strings.TrimSpace(strings.SplitN(file.ContentType, ";", 2)[0]), "message/rfc822") {
		return c.result(mapiNotFound)
	}
	msg, err := parseMessageContent(file.Data)
	if err != nil {
		return c.result(mapiCallFailed)
	}
	d := &mapiDraft{readOnly: true, codePage: page, subject: msg.Subject, normalized: msg.Subject, text: msg.Text, html: msg.HTML, from: msg.From, created: msg.SentDate, attachments: map[int]messageAttachment{}}
	for i, part := range msg.Attachments {
		d.attachments[i] = part
	}
	d.nextAttachment = len(d.attachments)
	if code := c.addDraftHandle(c.index, mapiObject{kind: mapiDraftObject, logon: o.logon, folder: o.folder, draft: d}); code != 0 {
		return c.result(code)
	}
	out := append(c.result(0), 0)
	out = binary.LittleEndian.AppendUint64(out, 0)
	out = mapiUnicode(append(out, 0, 1, 4), mapiLimitText(msg.Subject))
	return append(out, 0, 0, 0, 0, 0)
}
