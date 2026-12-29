// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"slices"
)

// MS-OXCTABL 2.2.2.4. Replace the restriction only after parsing the
// complete block. Evaluate synchronously even if TBL_ASYNC is allowed.
func (b *mapiROPBatch) restrictTable(ctx context.Context, r *mapiReader, handle uint32, index int, table mapiObject) []byte {
	flags := r.number(1)
	raw := r.take(int(r.number(2)))
	reply := func(code uint32) []byte { return mapiROPResult(ropRestrict, index, code) }
	switch table.kind {
	case mapiContentsObject, mapiHierarchyObject, mapiRulesTableObject, mapiPermissionsTableObject:
	case 0:
		return reply(mapiInvalidObject)
	default:
		return reply(mapiNotSupported)
	}
	if !b.folderAllowed(ctx, b.tree.folders[table.folder]) {
		return reply(mapiAccessDenied)
	}
	if r.bad || flags > 1 {
		return reply(mapiInvalidParameter)
	}
	table.restriction = nil
	if len(raw) > 0 {
		nodes := 128
		data := mapiReader{data: slices.Clone(raw)}
		filter := readRowFilter(&data, &nodes, 0)
		if filter == nil || data.bad || len(data.data) != 0 {
			return reply(mapiInvalidParameter)
		}
		filter.signature = mapiObjectID(b.user, "table restriction", string(raw))
		table.restriction = filter
	}
	table.position = 0
	if old := table.categories; old != nil {
		table.categories = &mapiCategories{levels: old.levels, expanded: old.expanded, aggregate: old.aggregate, nextBookmark: old.nextBookmark}
		table.categories.signature = b.categorySignature(table)
	}
	b.handles[handle] = table
	return append(reply(0), 0)
}

// MS-OXCTABL 3.2.5.14. A match positions the cursor ON the row, even
// when the response buffer only has room for HasRowData=false.
func (b *mapiROPBatch) findRow(ctx context.Context, r *mapiReader, handle uint32, index int, table mapiObject, budget int) ([]byte, uint32) {
	flags := r.number(1)
	data := mapiReader{data: r.take(int(r.number(2)))}
	origin := r.number(1)
	bookmark := r.take(int(r.number(2)))
	reply := func(code uint32) ([]byte, uint32) { return mapiROPResult(ropFindRow, index, code), 0 }
	if r.bad {
		return nil, mapiBadROP
	}
	switch table.kind {
	case mapiContentsObject, mapiHierarchyObject, mapiRulesTableObject, mapiPermissionsTableObject:
	case 0:
		return reply(mapiInvalidObject)
	default:
		return reply(mapiNotSupported)
	}
	if !b.folderAllowed(ctx, b.tree.folders[table.folder]) {
		return reply(mapiAccessDenied)
	}
	if flags > 1 || origin > 3 || (origin != 3 && len(bookmark) != 0) || table.columns == nil {
		return reply(mapiInvalidParameter)
	}
	nodes := 128
	filter := readRowFilter(&data, &nodes, 0)
	if filter == nil || data.bad || len(data.data) != 0 {
		return reply(mapiInvalidParameter)
	}
	if table.empty {
		return reply(mapiNotFound)
	}
	forward := flags == 0
	if origin == 0 {
		table.position = 0
	}
	if origin == 2 {
		table.position = int(^uint(0) >> 1)
	}
	var changed byte
	// Sort only once. The date index and unsorted tables can stream in pages.
	var sorted []mapiObject
	materialized := table.restriction != nil || len(table.sort) > 0 && !b.dateOrder(table)
	if table.faiTable && !materialized {
		// Read one bounded snapshot for the whole search, including
		// backward scans, rather than decoding every item on each page.
		var ok bool
		sorted, ok = b.associatedRows(ctx, table)
		if !ok {
			return reply(mapiCallFailed)
		}
		materialized = true
	} else if materialized {
		var ok bool
		sorted, ok = b.sortedTableRows(ctx, table)
		if !ok {
			return reply(mapiCallFailed)
		}
	}
	if origin == 3 {
		if len(bookmark) != 4 || table.categories == nil {
			return reply(mapiInvalidBookmark)
		}
		id, ok := table.categories.bookmarks[binary.LittleEndian.Uint32(bookmark)]
		if !ok {
			return reply(mapiInvalidBookmark)
		}
		table.position = len(sorted)
		if id != 0 {
			table.position = slices.IndexFunc(sorted, func(row mapiObject) bool { return b.tableRowInstanceID(row) == id })
			if table.position < 0 {
				changed = 1
				table.position = min(b.handles[handle].position, len(sorted))
			}
		}
	}
	for {
		if ctx.Err() != nil {
			return reply(mapiCallFailed)
		}
		var rows []mapiObject
		var total, pos int
		var ok bool
		if materialized {
			rows, total, pos, ok = mapiTableRowsPage(sorted, table.position, mapiMaxRows, forward)
		} else {
			rows, total, pos, ok = b.tablePage(ctx, table, mapiMaxRows, forward)
		}
		if !ok {
			return reply(mapiCallFailed)
		}
		for i, row := range rows {
			if !filter.matches(b, ctx, row) {
				continue
			}
			if budget < 8 {
				return nil, mapiBufferSmall
			}
			table.position = pos + i
			if !forward {
				table.position = pos - 1 - i
			}
			b.handles[handle] = table
			if row.kind == mapiMessageObject {
				b.rememberMessage(row.folder, row.message)
			} else if row.kind == mapiPIMObject {
				b.rememberObject(row.folder, row.pimID)
			}
			out := append(mapiROPResult(ropFindRow, index, 0), changed, 0)
			fields := b.propertyRow(ctx, row, table.columns, 0, nil, nil)
			if len(fields) <= budget-len(out) {
				out[7] = 1
				out = append(out, fields...)
			}
			return out, 0
		}
		if len(rows) == 0 || forward && pos+len(rows) >= total || !forward && pos <= len(rows) {
			return reply(mapiNotFound)
		}
		table.position = pos + len(rows)
		if !forward {
			table.position = pos - len(rows)
		}
	}
}

// RestrictionData in a mailbox ROP uses 16-bit counts and tagged property
// values, unlike the address book. Keep nested filters within the ROP slice.
type rowFilter struct {
	signature uint64
	op, rel   byte
	tag, arg  uint32
	value     mapiSortValue
	children  []*rowFilter
}

func readRowFilter(r *mapiReader, left *int, depth int) *rowFilter {
	if r.bad || depth >= 16 || *left == 0 {
		return nil
	}
	*left--
	f := &rowFilter{op: byte(r.number(1))}
	switch f.op {
	case 0, 1, 2:
		count := 1
		if f.op != 2 {
			count = int(r.number(2))
		}
		if count > *left {
			return nil
		}
		for range count {
			child := readRowFilter(r, left, depth+1)
			if child == nil {
				return nil
			}
			f.children = append(f.children, child)
		}
	case 3, 4:
		if f.op == 3 {
			f.arg = uint32(r.number(4))
			if f.arg&0xffff > 2 || f.arg & ^uint32(0x70003) != 0 {
				return nil
			}
		} else {
			f.rel = byte(r.number(1))
			if f.rel > 5 {
				return nil
			}
		}
		f.tag = uint32(r.number(4))
		kind := uint16(r.number(4))
		if kind != uint16(f.tag) {
			return nil
		}
		if f.op == 3 && kind != 0x001e && kind != 0x001f && kind != 0x0102 {
			return nil
		}
		switch kind {
		case 2, 3, 4, 5, 6, 7, 0xb, 0x14, 0x1e, 0x1f, 0x40, 0x102:
		default:
			return nil
		}
		raw := r.data
		mapiReadDraftValue(r, kind, 1252)
		if r.bad {
			return nil
		}
		f.value = decodeTableValue(raw[:len(raw)-len(r.data)], kind)
		if !f.value.present {
			return nil
		}
	case 5, 6, 7:
		f.rel = byte(r.number(1))
		f.tag = uint32(r.number(4))
		f.arg = uint32(r.number(4))
		if f.rel > 5 || f.op == 5 && uint16(f.tag) != uint16(f.arg) || f.op == 6 && (f.rel > 1 || uint16(f.tag) != 3) {
			return nil
		}
	case 8:
		f.tag = uint32(r.number(4))
	default:
		return nil
	}
	if r.bad {
		return nil
	}
	return f
}

func (f *rowFilter) matches(b *mapiROPBatch, ctx context.Context, row mapiObject) bool {
	switch f.op {
	case 0, 1:
		for _, child := range f.children {
			if child.matches(b, ctx, row) == (f.op == 1) {
				return f.op == 1
			}
		}
		return f.op == 0
	case 2:
		return !f.children[0].matches(b, ctx, row)
	}
	raw := b.property(ctx, row, f.tag)
	if raw == nil {
		return false
	}
	if f.op == 8 {
		return true
	}
	kind := uint16(f.tag)
	if f.op == 7 {
		size := len(raw)
		if kind == 0x102 {
			size -= 2
		}
		return nspiRel(cmp.Compare(int64(size), int64(f.arg)), f.rel)
	}
	if f.op == 3 {
		test := func(wire []byte) []byte {
			if kind == 0x102 {
				if len(wire) < 2 {
					return nil
				}
				return wire[2:]
			}
			r := mapiReader{data: wire}
			return []byte(nspiFuzzy(mapiDraftString(&r, kind == 0x1f, 1252), f.arg))
		}
		text, needle := test(raw), test(f.value.wire)
		switch f.arg & 0xffff {
		case 1:
			return bytes.Contains(text, needle)
		case 2:
			return bytes.HasPrefix(text, needle)
		}
		return bytes.Equal(text, needle)
	}
	a := decodeTableValue(raw, kind)
	if !a.present {
		return false
	}
	if f.op == 6 {
		return (uint32(a.number)&f.arg != 0) == (f.rel == 1)
	}
	other := f.value
	if f.op == 5 {
		other = decodeTableValue(b.property(ctx, row, f.arg), kind)
	}
	return other.present && nspiRel(a.compare(other, kind), f.rel)
}
