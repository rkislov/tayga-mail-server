// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"net/mail"
	"slices"
	"strings"
	"unicode/utf16"

	"golang.org/x/text/encoding/charmap"
)

type mapiDraftValue struct {
	raw  []byte
	text string
}

func mapiDraftString(r *mapiReader, wide bool, codePage uint16) string {
	if !wide {
		value := r.ascii(mapiRPCMaxPayload)
		switch codePage {
		case 65001:
			return strings.ToValidUTF8(value, "\ufffd")
		case 1251:
			value, _ = charmap.Windows1251.NewDecoder().String(value)
		default:
			value, _ = charmap.Windows1252.NewDecoder().String(value)
		}
		return value
	}
	units := make([]uint16, 0, min(len(r.data)/2, 256))
	for len(r.data) >= 2 {
		unit := uint16(r.number(2))
		if unit == 0 {
			return string(utf16.Decode(units))
		}
		units = append(units, unit)
	}
	r.bad = true
	return ""
}

// Tagged property blocks and recipient rows are length-delimited. A type
// whose layout is unknown fails that ROP without consuming the next one.
func mapiReadDraftValue(r *mapiReader, kind, codePage uint16) mapiDraftValue {
	switch kind {
	case 0x1002, 0x1003, 0x1004, 0x1005, 0x1006, 0x1007, 0x1014, 0x101e, 0x101f, 0x1040, 0x1048, 0x1102:
		// A multivalue field must be consumed even if this PIM model cannot
		// write it. Report a problem on that property, not the entire block.
		start := r.data
		n := r.number(4)
		if n > 4096 {
			r.bad = true
			return mapiDraftValue{}
		}
		for range n {
			mapiReadDraftValue(r, kind&^0x1000, codePage)
			if r.bad {
				return mapiDraftValue{}
			}
		}
		return mapiDraftValue{raw: start[:len(start)-len(r.data)]}
	case 0x0001:
		return mapiDraftValue{}
	case 0x000b:
		return mapiDraftValue{raw: r.take(1)}
	case 0x0002:
		return mapiDraftValue{raw: r.take(2)}
	case 0x0003, 0x0004, 0x000a:
		return mapiDraftValue{raw: r.take(4)}
	case 0x0005, 0x0006, 0x0007, 0x0014, 0x0040:
		return mapiDraftValue{raw: r.take(8)}
	case 0x0048:
		return mapiDraftValue{raw: r.take(16)}
	case 0x001e, 0x001f:
		return mapiDraftValue{text: mapiDraftString(r, kind == 0x001f, codePage)}
	case 0x00fb, 0x0102:
		return mapiDraftValue{raw: r.take(int(r.number(2)))}
	default:
		r.bad = true
		return mapiDraftValue{}
	}
}

func (b *mapiROPBatch) setDraftProperties(r *mapiReader, handle uint32, index int, object mapiObject) []byte {
	block := mapiReader{data: r.take(int(r.number(2)))}
	if !b.draftWritable(handle, object) {
		return mapiROPResult(ropSetProperties, index, mapiAccessDenied)
	}
	count := int(block.number(2))
	if count > mapiMaxColumns || count > len(block.data)/4 {
		return mapiROPResult(ropSetProperties, index, mapiBadROP)
	}
	next := *object.draft
	out := append(mapiROPResult(ropSetProperties, index, 0), 0, 0)
	problems := uint16(0)
	for i := 0; i < count; i++ {
		tag := uint32(block.number(4))
		value := mapiReadDraftValue(&block, uint16(tag), next.codePage)
		if block.bad {
			return mapiROPResult(ropSetProperties, index, mapiNotSupported)
		}
		if status := b.applyDraftProperty(&next, tag, value); status != 0 {
			out = binary.LittleEndian.AppendUint16(out, uint16(i))
			out = append(out, mapiWords(tag, status)...)
			problems++
		}
	}
	if block.bad || len(block.data) != 0 {
		return mapiROPResult(ropSetProperties, index, mapiBadROP)
	}
	if !b.fitsDraft(handle, &next) {
		return mapiROPResult(ropSetProperties, index, mapiOutOfMemory)
	}
	binary.LittleEndian.PutUint16(out[6:], problems)
	object.draft = &next
	b.handles[handle] = object
	return out
}

func (b *mapiROPBatch) applyDraftProperty(draft *mapiDraft, tag uint32, value mapiDraftValue) uint32 {
	kind := uint16(tag)
	if kind == 0x001e || kind == 0x001f {
		switch tag >> 16 {
		case 0x0037:
			if len(value.text) > 1024 {
				return mapiOutOfMemory
			}
			draft.subject = value.text
		case 0x003d:
			if len(value.text) > 128 {
				return mapiOutOfMemory
			}
			draft.prefix = value.text
		case 0x0e1d:
			if len(value.text) > 1024 {
				return mapiOutOfMemory
			}
			draft.normalized = value.text
		case 0x1000:
			draft.text = value.text
		case 0x001a:
			switch {
			case strings.EqualFold(value.text, "IPM.Note"):
				draft.ndr = false
			case draft.importOnly && strings.EqualFold(value.text, mapiNDRClass):
				draft.ndr = true
			default:
				return mapiNotSupported
			}
		case 0x0064: // PidTagSentRepresentingAddressType
			draft.fromType = strings.ToUpper(value.text)
		case 0x0065: // PidTagSentRepresentingEmailAddress
			draft.from, draft.fromSMTP = value.text, ""
		case 0x5d02: // PidTagSentRepresentingSmtpAddress
			draft.fromSMTP = value.text
		default:
			return mapiNotSupported
		}
		return 0
	}
	switch tag {
	case 0x10130102:
		draft.html = strings.ToValidUTF8(string(value.raw), "\ufffd")
	case 0x0e070003: // The unsent/read flags are tracked by the draft lifecycle.
	case 0x0e01000b:
		draft.deleteAfter = value.raw[0] != 0
	case 0x674000fb: // Only the authenticated mailbox's Sent folder is supported.
		if len(value.raw) != 21 || value.raw[0] != 1 || binary.LittleEndian.Uint64(value.raw[1:]) != b.tree.special[6] {
			return mapiNotSupported
		}
		draft.sentCopy = true
	case 0x0e0a0102: // PidTagSentMailEntryId
		if !bytes.Equal(value.raw, b.folderEntryID(b.tree.special[6])) {
			return mapiNotSupported
		}
		draft.sentCopy = true
	default:
		return mapiNotSupported
	}
	return 0
}

func (b *mapiROPBatch) modifyDraftRecipients(ctx context.Context, r *mapiReader, op byte, handle uint32, index int, object mapiObject) []byte {
	writable := b.draftWritable(handle, object)
	if op == ropRemoveRecipients {
		r.take(4) // Reserved.
		if !writable {
			return mapiROPResult(op, index, mapiAccessDenied)
		}
		next := *object.draft
		delete(b.directEX, handle)
		next.recipients = nil
		next.rejectedRows = nil
		next.resetRecipients = false
		object.draft = &next
		b.handles[handle] = object
		return mapiROPResult(op, index, 0)
	}
	tags := mapiReadTags(r, int(r.number(2)))
	count := int(r.number(2))
	if count > mapiMaxRecipients {
		r.bad = true
		return nil
	}
	next := mapiDraft{}
	if writable {
		next = *object.draft
		next.recipients = make(map[uint32]mapiRecipient, len(next.recipients)+count)
		maps.Copy(next.recipients, object.draft.recipients)
		next.rejectedRows = maps.Clone(next.rejectedRows)
	}
	status := uint32(0)
	touched := make([]uint32, 0, count)
	for range count {
		id, kind := uint32(r.number(4)), byte(r.number(1))
		row := r.take(int(r.number(2)))
		if r.bad {
			return nil
		}
		touched = append(touched, id)
		if !writable || status != 0 {
			continue
		}
		delete(next.rejectedRows, id)
		if len(row) == 0 {
			delete(next.recipients, id)
			continue
		}
		entry, ok := b.readDraftRecipient(ctx, mapiReader{data: row}, tags, next.codePage)
		// RecipientType also carries resend (0x10) and already delivered (0x80).
		if !ok || kind&^0x93 != 0 || kind&3 == 0 {
			if trace := traceRequestFromContext(ctx); trace != nil && len(trace.MAPIRecipientErrors) < 8 {
				var flags uint16
				if len(row) >= 2 {
					flags = binary.LittleEndian.Uint16(row)
				}
				trace.MAPIRecipientErrors = append(trace.MAPIRecipientErrors, fmt.Sprintf("kind=%02x flags=%04x columns=%d parsed=%t", kind, flags, len(tags), ok))
			}
			status = mapiInvalidRecipients
			continue
		}
		entry.kind = kind
		next.recipients[id] = entry
	}
	if !writable {
		return mapiROPResult(op, index, mapiAccessDenied)
	}
	if status == 0 && (len(next.recipients) > mapiMaxRecipients || !b.fitsDraft(handle, &next)) {
		status = mapiOutOfMemory
	}
	if status != 0 {
		prior := *object.draft
		prior.rejectedRows = make(map[uint32]bool)
		maps.Copy(prior.rejectedRows, object.draft.rejectedRows)
		for _, id := range touched {
			if !prior.rejectedRows[id] && len(prior.rejectedRows) >= mapiMaxRecipients {
				// Bound repeated failures. Only RemoveAllRecipients can reset this state.
				prior.resetRecipients = true
				break
			}
			prior.rejectedRows[id] = true
		}
		object.draft = &prior
		b.handles[handle] = object
		return mapiROPResult(op, index, status)
	}
	// Keep handoff eligibility inside this Execute batch. Never reuse
	// the exception for a cached row, a deletion or a mixed recipient list.
	delete(b.directEX, handle)
	if count == 1 && len(next.recipients) == 1 {
		if entry := next.recipients[touched[0]]; entry.localEX && entry.otherTransport && entry.kind == 1 {
			if b.directEX == nil {
				b.directEX = make(map[uint32]string)
			}
			b.directEX[handle] = entry.address.Address
		}
	}
	object.draft = &next
	b.handles[handle] = object
	return mapiROPResult(op, index, 0)
}

func (b *mapiROPBatch) readDraftRecipient(ctx context.Context, r mapiReader, tags []uint32, codePage uint16) (mapiRecipient, bool) {
	flags := r.number(2)
	var dn, addr, name, addrType string
	switch flags & 7 {
	case 0:
		if flags&0x8000 != 0 {
			addrType = r.ascii(64)
		}
	case 1:
		prefix := int(r.number(1))
		r.take(1) // Display type.
		dn = r.ascii(1024)
		// Accept a shortened local DN only if the prefix advertised at
		// Connect reconstructs an exact local directory name.
		if prefix != 0 {
			if prefix > len(mapiRecipientPrefix) {
				return mapiRecipient{}, false
			}
			dn = mapiRecipientPrefix[:prefix] + dn
			if !strings.HasPrefix(strings.ToLower(dn), strings.ToLower(mapiRecipientPrefix)) {
				return mapiRecipient{}, false
			}
		}
		if dn == "" {
			return mapiRecipient{}, false
		}
	case 3:
		addrType = "SMTP"
	default:
		return mapiRecipient{}, false
	}
	wide := flags&0x0200 != 0
	if flags&0x0008 != 0 {
		addr = mapiDraftString(&r, wide, codePage)
	}
	if flags&0x0010 != 0 {
		name = mapiDraftString(&r, wide, codePage)
	}
	if flags&0x0400 != 0 {
		mapiDraftString(&r, wide, codePage)
	}
	if flags&0x0020 != 0 {
		mapiDraftString(&r, wide, codePage)
	}
	count := int(r.number(2))
	if r.bad || count > len(tags) {
		return mapiRecipient{}, false
	}
	var smtp, searchSMTP string
	var assigned bool
	if count > 0 || len(r.data) != 0 {
		rowFlag := r.number(1)
		if rowFlag > 1 {
			return mapiRecipient{}, false
		}
		for _, tag := range tags[:count] {
			kind := uint16(tag)
			if kind == 0 {
				kind = uint16(r.number(2))
			}
			if rowFlag == 1 {
				switch r.number(1) {
				case 0x01:
					continue // The property is not present.
				case 0x0a:
					r.take(4)
					continue
				case 0:
				default:
					return mapiRecipient{}, false
				}
			}
			value := mapiReadDraftValue(&r, kind, codePage)
			if r.bad {
				return mapiRecipient{}, false
			}
			switch tag >> 16 {
			case 0x3001:
				if name == "" {
					name = value.text
				}
			case 0x3002:
				if addrType == "" {
					addrType = value.text
				}
			case 0x3003:
				if addr == "" {
					addr = value.text
				}
			case 0x0e0f: // PR_RESPONSIBILITY explicitly set by another provider.
				assigned = assigned || kind == 0x000b && len(value.raw) == 1 && value.raw[0] != 0
			case 0x39fe:
				smtp = value.text
			case 0x300b:
				if kind == 0x0102 && len(value.raw) > 5 && strings.EqualFold(string(value.raw[:5]), "SMTP:") {
					searchSMTP = strings.TrimSuffix(string(value.raw[5:]), "\x00")
				}
			}
		}
	}
	if r.bad || len(r.data) != 0 {
		return mapiRecipient{}, false
	}
	if dn == "" && strings.EqualFold(addrType, "EX") {
		dn = addr
	}
	if smtp == "" && (addr == "" || dn != "") {
		smtp = searchSMTP
	}
	// A foreign legacyExchangeDN cannot be resolved by the local GAL.
	// A local DN must still pass directory visibility and tenant checks.
	remote := strings.HasPrefix(strings.ToLower(dn), "/o=") && !strings.HasPrefix(strings.ToLower(dn), "/o=tayga/")
	if remote && smtp != "" {
		addr = smtp
	} else if dn != "" {
		gal, err := domainGALEnabled(ctx, b.store, b.user)
		if err != nil {
			return mapiRecipient{}, false
		}
		if addr, err = mapiDirectoryRecipientAddress(ctx, b.store, b.user, dn, gal); err != nil || addr == "" {
			return mapiRecipient{}, false
		}
	} else if smtp != "" {
		addr = smtp
	} else if addrType != "" && !strings.EqualFold(addrType, "SMTP") {
		return mapiRecipient{}, false
	}
	if len(addr) > 1024 || len(name) > 1024 || strings.ContainsAny(addr+name, "\r\n\x00") {
		return mapiRecipient{}, false
	}
	parsed, err := mail.ParseAddress(addr)
	if err != nil || !strings.ContainsRune(parsed.Address, '@') {
		return mapiRecipient{}, false
	}
	if name != "" {
		parsed.Name = name
	}
	entry := mapiRecipient{address: *parsed, otherTransport: flags&0x80 != 0 || assigned}
	// Only an exact, resolved EX user in this directory can be the
	// target of the Outlook spooler's direct local handoff.
	localID, local := strings.CutPrefix(strings.ToLower(dn), strings.ToLower(mapiRecipientPrefix))
	if local && flags&7 == 1 && !assigned && !strings.HasPrefix(localID, "group:") && (smtp == "" || strings.EqualFold(smtp, parsed.Address)) {
		entry.localEX = true
	}
	return entry, true
}

func (b *mapiROPBatch) readDraftRecipients(r *mapiReader, index int, object mapiObject, budget int) ([]byte, uint32) {
	first := uint32(r.number(4))
	r.take(2) // Reserved.
	if object.kind != mapiDraftObject {
		return mapiROPResult(ropReadRecipients, index, mapiInvalidObject), 0
	}
	out, more := appendDraftRecipientRows(mapiROPResult(ropReadRecipients, index, 0), object.draft, first, budget, true)
	if len(out) == 7 && more {
		return nil, mapiBufferSmall
	}
	return out, 0
}

func appendDraftRecipientRows(out []byte, draft *mapiDraft, first uint32, budget int, includeID bool) ([]byte, bool) {
	countAt := len(out)
	out = append(out, 0)
	for _, id := range slices.Sorted(maps.Keys(draft.recipients)) {
		if id < first {
			continue
		}
		entry := draft.recipients[id]
		flags := uint16(0x020b) // Unicode SMTP with an email address.
		if entry.otherTransport {
			flags |= 0x80
		}
		if entry.address.Name != "" {
			flags |= 0x0010
		}
		row := mapiUnicode(binary.LittleEndian.AppendUint16(nil, flags), entry.address.Address)
		if entry.address.Name != "" {
			row = mapiUnicode(row, entry.address.Name)
		}
		row = append(row, 0, 0, 0)
		prefix := 7
		if includeID {
			prefix += 4
		}
		if prefix+len(row) > budget-len(out) {
			return out, true
		}
		if includeID {
			out = binary.LittleEndian.AppendUint32(out, id)
		}
		out = append(out, entry.kind, 0xb0, 0x04, 0, 0) // Unicode code page 1200.
		out = binary.LittleEndian.AppendUint16(out, uint16(len(row)))
		out = append(out, row...)
		out[countAt]++
	}
	return out, false
}
