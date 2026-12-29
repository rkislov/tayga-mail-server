// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
)

// MS-OXCFOLD 2.2.1.4 and 2.2.1.5 use different flag sets for Set and Get.
const (
	searchStop       = 0x1
	searchRestart    = 0x2
	searchRecursive  = 0x4
	searchShallow    = 0x8
	searchIndexed    = 0x10000
	searchNonIndexed = 0x20000
	searchStatic     = 0x40000

	searchNotInitialized = 0x80040605
	searchTooComplex     = 0x80040117
)

type folderSearch struct {
	Restriction []byte
	Folders     []uint64
	Flags       uint32
	// A non-nil slice, including an empty one, freezes membership. Persist
	// only links, never message data or any authority to open those links.
	Snapshot []string
}

func (s folderSearch) filter() (*rowFilter, bool) {
	if len(s.Restriction) == 0 {
		return nil, true
	}
	data := mapiReader{data: s.Restriction}
	left := 128
	f := readRowFilter(&data, &left, 0)
	return f, f != nil && !data.bad && len(data.data) == 0
}

// RopGetSearchCriteria requests the wire format independently of the
// encoding used by the client that saved the search. Keep the saved filter
// intact and convert both property tags and the original, case-sensitive text.
func appendSearchRestriction(out []byte, f *rowFilter, wide bool) []byte {
	out = append(out, f.op)
	switch f.op {
	case 0, 1, 2:
		if f.op != 2 {
			out = binary.LittleEndian.AppendUint16(out, uint16(len(f.children)))
		}
		for _, child := range f.children {
			out = appendSearchRestriction(out, child, wide)
		}
	case 3, 4:
		if f.op == 3 {
			out = binary.LittleEndian.AppendUint32(out, f.arg)
		} else {
			out = append(out, f.rel)
		}
		tag, wire := f.tag, f.value.wire
		kind := uint16(tag)
		if kind == 0x1e && wide || kind == 0x1f && !wide {
			r := mapiReader{data: wire}
			text := mapiDraftString(&r, !wide, 1252)
			tag ^= 1
			if wide {
				wire = mapiUnicode(nil, text)
			} else {
				wire = mapiDirectoryString(text, 1252)
			}
		}
		out = append(out, mapiWords(tag, tag)...)
		out = append(out, wire...)
	case 5, 6, 7:
		out = append(append(out, f.rel), mapiWords(f.tag, f.arg)...)
	case 8:
		out = binary.LittleEndian.AppendUint32(out, f.tag)
	}
	return out
}

func (c *mapiCall) searchCriteria(f mapiFolder) []byte {
	r := c.r
	var q folderSearch
	var wide, restriction, folders bool
	if c.op == ropSetSearchCriteria {
		q.Restriction = r.take(int(r.number(2)))
		q.Folders = c.ids()
		q.Flags = uint32(r.number(4))
	} else {
		wide = r.number(1) != 0 // UseUnicode
		restriction = r.number(1) != 0
		folders = r.number(1) != 0
	}
	if r.bad {
		return c.result(mapiInvalidParameter)
	}
	if c.object.kind != mapiFolderObject {
		return c.result(mapiNotSupported)
	}
	if f.shared {
		return c.result(mapiAccessDenied)
	}
	if f.folderType != mapiSearchFolder {
		return c.result(0x461)
	}
	var prev folderSearch
	old, code := c.localState(c.ctx, f.fid, localSearch, &prev)
	if code != 0 {
		return c.result(code)
	}
	if c.op == ropGetSearchCriteria {
		if old == nil {
			return c.result(searchNotInitialized)
		}
		if !restriction {
			prev.Restriction = nil
		} else if len(prev.Restriction) > 0 {
			filter, ok := prev.filter()
			if !ok {
				return c.result(searchTooComplex)
			}
			prev.Restriction = appendSearchRestriction(nil, filter, wide)
			if len(prev.Restriction) > 65535 {
				return c.result(searchTooComplex)
			}
		}
		if !folders {
			prev.Folders = nil
		}
		out := binary.LittleEndian.AppendUint16(c.result(0), uint16(len(prev.Restriction)))
		out = append(out, prev.Restriction...)
		out = append(out, c.logonID)
		out = binary.LittleEndian.AppendUint16(out, uint16(len(prev.Folders)))
		for _, id := range prev.Folders {
			out = binary.LittleEndian.AppendUint64(out, id)
		}
		// SEARCH_COMPLETE | TWIR_TOTALLY. Population is synchronous.
		flags := uint32(0x08001000) | prev.Flags&searchRecursive
		if prev.Flags&searchStatic != 0 {
			flags |= 0x10000
		}
		return append(out, mapiWords(flags)...)
	}

	// Accept legacy foreground/background hints (including the example in
	// MS-OXCFOLD section 4) without changing the execution strategy.
	const validFlags = searchStop | searchRestart | searchRecursive | searchShallow | 0x30 | searchIndexed | searchNonIndexed | searchStatic
	if q.Flags & ^uint32(validFlags) != 0 || q.Flags&3 == 3 || q.Flags&12 == 12 || q.Flags&0x30 == 0x30 || q.Flags&(searchIndexed|searchNonIndexed) == searchIndexed|searchNonIndexed {
		return c.result(mapiInvalidParameter)
	}
	if q.Flags&searchStop != 0 {
		// STOP_SEARCH only interrupts initial population. It must not turn a
		// completed dynamic search into a static one (MS-OXCFOLD 3.2.5.4).
		if old == nil {
			return c.result(searchNotInitialized)
		}
		return c.result(0)
	}
	if len(q.Restriction) == 0 {
		q.Restriction = prev.Restriction
	}
	if len(q.Folders) == 0 {
		q.Folders = prev.Folders
	}
	if len(q.Folders) == 0 || len(q.Restriction) == 0 {
		return c.result(searchNotInitialized)
	}
	if _, ok := q.filter(); !ok {
		return c.result(searchTooComplex)
	}
	for _, id := range q.Folders {
		scope := c.tree.folders[id]
		if scope.folderType == mapiSearchFolder {
			return c.result(0x490)
		}
		if !c.folderAllowed(c.ctx, scope) {
			return c.result(mapiNotFound)
		}
	}
	if q.Flags&searchStatic != 0 {
		items, ok := c.searchRows(c.ctx, q)
		if !ok {
			return c.result(searchTooComplex)
		}
		q.Snapshot = make([]string, 0, len(items))
		for _, item := range items {
			q.Snapshot = append(q.Snapshot, item.message.ID)
		}
	}
	return c.putState(f.fid, localSearch, old, q)
}

func (b *mapiROPBatch) searchContents(ctx context.Context, id uint64) ([]mapiObject, bool) {
	var q folderSearch
	if _, code := b.localState(ctx, id, localSearch, &q); code != 0 {
		return nil, false
	}
	return b.searchRows(ctx, q)
}

func (b *mapiROPBatch) searchRows(ctx context.Context, q folderSearch) ([]mapiObject, bool) {
	filter, ok := q.filter()
	if !ok {
		return nil, false
	}
	var out []mapiObject
	scope := map[uint64]bool{}
	for _, id := range q.Folders {
		if scope[id] || !b.folderAllowed(ctx, b.tree.folders[id]) {
			continue
		}
		scope[id] = true
		if q.Flags&searchRecursive != 0 {
			for _, child := range b.visibleChildren(ctx, id, true) {
				scope[child.fid] = true
			}
		}
	}
	frozen := make(map[string]bool, len(q.Snapshot))
	for _, id := range q.Snapshot {
		frozen[id] = true
	}
	for _, id := range b.tree.order {
		f := b.tree.folders[id]
		if !scope[id] || f.mailbox == "" || !b.folderAllowed(ctx, f) {
			continue
		}
		// Resolve every link against the currently accessible mailbox, even when
		// the saved list was populated while the user still had a shared grant.
		items, status := b.selectMail(ctx, f, nil, true)
		if status == mapiAccessDenied {
			continue
		}
		if status != 0 {
			return nil, false
		}
		for _, item := range items {
			if ctx.Err() != nil || item.MailboxID != f.mailbox {
				return nil, false
			}
			row := mapiObject{kind: mapiMessageObject, folder: f.fid, message: item}
			if q.Snapshot != nil {
				if !frozen[item.ID] {
					continue
				}
			} else if filter != nil && !filter.matches(b, ctx, row) {
				continue
			}
			if len(out) == mapiMaxSortedRows {
				return nil, false
			}
			out = append(out, row)
		}
	}
	return out, true
}
