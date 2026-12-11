// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"maps"
	"slices"
)

const (
	mapiInvalidBookmark      = 0x80040405
	mapiMaxCategoryBookmarks = 256
)

func (b *mapiROPBatch) categoryBookmark(ctx context.Context, r *mapiReader, op byte, handle uint32, index int, table mapiObject, budget int) ([]byte, uint32) {
	var data []byte
	var rowID uint64
	var instance, wanted uint64
	var seek int64
	switch op {
	case ropGetCollapseState:
		rowID, instance = r.number(8), r.number(4)
	case ropSetCollapseState, ropSeekRowBookmark, ropFreeBookmark:
		data = r.take(int(r.number(2)))
		if op == ropSeekRowBookmark {
			seek, wanted = int64(int32(r.number(4))), r.number(1)
		}
	}
	if r.bad {
		return nil, mapiBadROP
	}
	reply := func(status uint32) []byte { return mapiROPResult(op, index, status) }
	if table.kind != mapiContentsObject || table.categories == nil {
		return reply(mapiNotSupported), 0
	}
	if !b.folderAllowed(ctx, b.tree.folders[table.folder]) {
		return reply(mapiAccessDenied), 0
	}
	if instance != 0 || wanted > 1 {
		return reply(mapiInvalidParameter), 0
	}
	state := *table.categories
	var bookmark uint32
	if op == ropSeekRowBookmark || op == ropFreeBookmark {
		if len(data) != 4 {
			return reply(mapiInvalidBookmark), 0
		}
		bookmark = binary.LittleEndian.Uint32(data)
		var ok bool
		rowID, ok = state.bookmarks[bookmark]
		if !ok {
			return reply(mapiInvalidBookmark), 0
		}
	}
	if op == ropFreeBookmark {
		if budget < 6 {
			return nil, mapiBufferSmall
		}
		state.bookmarks = maps.Clone(state.bookmarks)
		delete(state.bookmarks, bookmark)
		table.categories = &state
		b.handles[handle] = table
		return reply(0), 0
	}
	if op == ropSetCollapseState {
		var ok bool
		rowID, ok = state.restore(data)
		if !ok {
			return reply(mapiInvalidBookmark), 0
		}
	}
	root, ok := b.categorizeTable(ctx, table)
	if !ok {
		return reply(mapiCallFailed), 0
	}
	rows := state.visibleRows(root, table.folder)
	position := len(rows)
	if rowID != 0 {
		position = slices.IndexFunc(rows, func(row mapiObject) bool { return b.tableRowInstanceID(row) == rowID })
	}
	out := reply(0)
	switch op {
	case ropGetCollapseState:
		if position < 0 {
			return reply(mapiNotFound), 0
		}
		data = state.serialize(rowID)
		out = append(binary.LittleEndian.AppendUint16(out, uint16(len(data))), data...)
	case ropCreateBookmark, ropSetCollapseState:
		if len(state.bookmarks) >= mapiMaxCategoryBookmarks {
			return reply(mapiOutOfMemory), 0
		}
		if op == ropCreateBookmark {
			position = min(table.position, len(rows))
			if position < len(rows) {
				rowID = b.tableRowInstanceID(rows[position])
			}
		} else if position < 0 {
			// A persisted view can refer to an item that has since been deleted.
			position, rowID = 0, 0
			if len(rows) != 0 {
				rowID = b.tableRowInstanceID(rows[0])
			}
		}
		state.bookmarks = maps.Clone(state.bookmarks)
		if state.bookmarks == nil {
			state.bookmarks = make(map[uint32]uint64)
		}
		for {
			state.nextBookmark++
			if _, used := state.bookmarks[state.nextBookmark]; !used {
				break
			}
		}
		state.bookmarks[state.nextBookmark] = rowID
		table.position = position
		out = binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint16(out, 4), state.nextBookmark)
	case ropSeekRowBookmark:
		hidden := position < 0
		if hidden {
			position = min(table.position, len(rows))
		}
		actual := max(-int64(position), min(seek, int64(len(rows)-position)))
		table.position = position + int(actual)
		out = append(out, byte(bool01(hidden)), byte(bool01(actual != seek)))
		if wanted == 0 {
			actual = 0
		}
		out = binary.LittleEndian.AppendUint32(out, uint32(int32(actual)))
	}
	if len(out) > budget {
		return nil, mapiBufferSmall
	}
	table.categories = &state
	b.handles[handle] = table
	return out, 0
}

func (state *mapiCategories) serialize(rowID uint64) []byte {
	out := binary.LittleEndian.AppendUint64([]byte{1}, state.signature)
	out = binary.LittleEndian.AppendUint64(out, rowID)
	out = append(out, byte(state.expanded))
	out = binary.LittleEndian.AppendUint16(out, uint16(len(state.overrides)))
	for _, id := range slices.Sorted(maps.Keys(state.overrides)) {
		out = binary.LittleEndian.AppendUint64(out, id)
		out = append(out, byte(bool01(state.overrides[id])))
	}
	return out
}

func (state *mapiCategories) restore(data []byte) (uint64, bool) {
	r := mapiReader{data: data}
	version, signature, rowID, expanded, count := r.number(1), r.number(8), r.number(8), int(r.number(1)), int(r.number(2))
	if r.bad || version != 1 || signature != state.signature || expanded > state.levels ||
		count > mapiMaxCategoryOverrides || len(r.data) != count*9 {
		return 0, false
	}
	overrides := make(map[uint64]bool, count)
	for range count {
		id, flag := r.number(8), r.number(1)
		if id&0xffff != 0xfffe || flag > 1 {
			return 0, false
		}
		if _, duplicate := overrides[id]; duplicate {
			return 0, false
		}
		overrides[id] = flag != 0
	}
	state.expanded, state.overrides = expanded, overrides
	return rowID, true
}
