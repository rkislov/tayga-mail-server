// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

const (
	mapiCategoryNotExpanded  = 0x000004f7
	mapiCategoryNotCollapsed = 0x000004f8
	mapiMaxCategoryOverrides = 2048
)

type mapiCategories struct {
	levels, expanded int
	aggregate        *mapiSortKey
	signature        uint64
	overrides        map[uint64]bool
	bookmarks        map[uint32]uint64
	nextBookmark     uint32
}

type mapiCategory struct {
	id       uint64
	parent   *mapiCategory
	depth    int
	tag      uint32
	value    mapiSortValue
	maxTag   uint32
	max      mapiSortValue
	unread   int
	total    int
	children []*mapiCategory
	messages []mapiSortedRow
}

func (b *mapiROPBatch) categorySignature(table mapiObject) uint64 {
	var key strings.Builder
	if table.faiTable {
		key.WriteString("fai:")
	}
	fmt.Fprintf(&key, "%016x:%t:%d:", table.folder, table.empty, table.categories.levels)
	if table.restriction != nil {
		fmt.Fprintf(&key, "filter:%016x:", table.restriction.signature)
	}
	for _, sort := range table.sort {
		fmt.Fprintf(&key, "%08x:%t:", sort.tag, sort.descending)
	}
	if aggregate := table.categories.aggregate; aggregate != nil {
		fmt.Fprintf(&key, "%08x", aggregate.tag)
	}
	return mapiObjectID(b.user, "table sort", key.String())
}

func (b *mapiROPBatch) categorizeTable(ctx context.Context, table mapiObject) (*mapiCategory, bool) {
	rows, ok := b.sortedTableSource(ctx, table)
	if !ok {
		return nil, false
	}
	root := &mapiCategory{id: table.categories.signature, depth: -1}
	b.buildCategories(table, root, rows)
	return root, true
}

func (b *mapiROPBatch) buildCategories(table mapiObject, parent *mapiCategory, rows []mapiSortedRow) {
	depth := parent.depth + 1
	if depth == table.categories.levels {
		parent.messages = rows
		for _, row := range rows {
			if row.object.message != nil && !storage.HasFlag(row.object.message.Flags, `\Seen`) {
				parent.unread++
			}
		}
		return
	}
	tag := table.sort[depth].tag
	kind := uint16(tag)
	for start := 0; start < len(rows); {
		value := rows[start].keys[depth]
		end := start + 1
		for end < len(rows) && rows[end].keys[depth].compare(value, kind) == 0 {
			end++
		}
		token := fmt.Sprintf("%016x:%08x:%t:%d:%g:%s", parent.id, tag, value.present, value.number, value.fraction, value.text)
		if kind == 0x0102 {
			token += ":" + string(value.wire)
		}
		id := mapiObjectID(b.user, "category", token)&^0xffff | 0xfffe
		group := &mapiCategory{id: id, parent: parent, depth: depth, tag: tag, value: value, total: end - start}
		b.buildCategories(table, group, rows[start:end])
		parent.unread += group.unread
		parent.children = append(parent.children, group)
		if aggregate := table.categories.aggregate; aggregate != nil && depth+1 == table.categories.levels {
			group.maxTag = aggregate.tag
			for _, row := range rows[start:end] {
				if row.max.compare(group.max, uint16(aggregate.tag)) > 0 {
					group.max = row.max
				}
			}
		}
		start = end
	}
	if table.categories.aggregate != nil && depth+1 == table.categories.levels {
		slices.SortStableFunc(parent.children, func(a, b *mapiCategory) int {
			return b.max.compare(a.max, uint16(a.maxTag))
		})
	}
}

func (state *mapiCategories) isExpanded(group *mapiCategory) bool {
	if expanded, changed := state.overrides[group.id]; changed {
		return expanded
	}
	return group.depth < state.expanded
}

func (state *mapiCategories) visibleRows(root *mapiCategory, folder uint64) []mapiObject {
	return state.appendVisible(nil, root, folder)
}

func (state *mapiCategories) appendVisible(rows []mapiObject, group *mapiCategory, folder uint64) []mapiObject {
	for _, child := range group.children {
		expanded := state.isExpanded(child)
		rows = append(rows, mapiObject{kind: mapiCategoryObject, folder: folder,
			category: child, categoryDepth: child.depth, categoryExpanded: expanded})
		if expanded {
			rows = state.appendVisible(rows, child, folder)
		}
	}
	for _, leaf := range group.messages {
		object := leaf.object
		object.categoryDepth = group.depth + 1
		rows = append(rows, object)
	}
	return rows
}

func categorySpan(rows []mapiObject, id uint64) (int, int) {
	index := slices.IndexFunc(rows, func(row mapiObject) bool { return row.category != nil && row.category.id == id })
	if index < 0 {
		return -1, -1
	}
	end := index + 1
	for end < len(rows) && rows[end].categoryDepth > rows[index].categoryDepth {
		end++
	}
	return index, end
}

func (b *mapiROPBatch) changeCategory(ctx context.Context, r *mapiReader, op byte, handle uint32, index int, table mapiObject, budget int) ([]byte, uint32) {
	maxRows := 0
	expand := op == ropExpandRow
	if expand {
		maxRows = int(r.number(2))
	}
	id := r.number(8)
	if r.bad {
		return nil, mapiBadROP
	}
	reply := func(status uint32) []byte { return mapiROPResult(op, index, status) }
	if table.kind != mapiContentsObject {
		return reply(mapiNotSupported), 0
	}
	if !b.folderAllowed(ctx, b.tree.folders[table.folder]) {
		return reply(mapiAccessDenied), 0
	}
	if table.categories == nil {
		return reply(mapiNotFound), 0
	}
	root, ok := b.categorizeTable(ctx, table)
	if !ok {
		return reply(mapiCallFailed), 0
	}
	before := table.categories.visibleRows(root, table.folder)
	first, end := categorySpan(before, id)
	if first < 0 {
		return reply(mapiNotFound), 0
	}
	if before[first].categoryExpanded == expand {
		if expand {
			return reply(mapiCategoryNotCollapsed), 0
		}
		return reply(mapiCategoryNotExpanded), 0
	}
	state := *table.categories
	state.overrides = maps.Clone(state.overrides)
	if expand == (before[first].categoryDepth < state.expanded) {
		delete(state.overrides, id)
	} else {
		if len(state.overrides) >= mapiMaxCategoryOverrides {
			return reply(mapiOutOfMemory), 0
		}
		if state.overrides == nil {
			state.overrides = make(map[uint64]bool)
		}
		state.overrides[id] = expand
	}
	out := reply(0)
	table.position = min(table.position, len(before))
	if expand {
		after := state.visibleRows(root, table.folder)
		_, last := categorySpan(after, id)
		out = binary.LittleEndian.AppendUint32(out, uint32(last-first-1))
		out = binary.LittleEndian.AppendUint16(out, 0)
		written := 0
		for _, row := range after[first+1 : last] {
			if written >= min(maxRows, mapiMaxRows) || table.columns == nil {
				break
			}
			wire := b.propertyRow(ctx, row, table.columns, 0, nil, nil)
			if len(out)+len(wire) > budget {
				break
			}
			out = append(out, wire...)
			written++
			if row.message != nil {
				b.rememberMessage(row.folder, row.message)
			} else if row.kind == mapiPIMObject {
				b.rememberObject(row.folder, row.pimID)
			}
		}
		binary.LittleEndian.PutUint16(out[10:], uint16(written))
		if table.position > first {
			table.position += last - first - 1
		}
	} else {
		out = binary.LittleEndian.AppendUint32(out, uint32(end-first-1))
		if table.position > first {
			table.position = max(first+1, table.position-(end-first-1))
		}
	}
	if len(out) > budget {
		return nil, mapiBufferSmall
	}
	table.categories = &state
	b.handles[handle] = table
	return out, 0
}

func (b *mapiROPBatch) tableRowInstanceID(object mapiObject) uint64 {
	switch object.kind {
	case mapiCategoryObject:
		return object.category.id
	case mapiMessageObject:
		return b.messageID(object.message.ID)
	case mapiAssociatedObject:
		return mapiReplicaID(object.associated.key)
	case mapiPIMObject:
		return b.messageID(object.pimID)
	default:
		return 0
	}
}

func (b *mapiROPBatch) tableRowProperty(object mapiObject, tag uint32) []byte {
	switch tag {
	case 0x0ff50003: // PidTagRowType
		switch {
		case object.category == nil:
			return mapiWords(1)
		case object.categoryExpanded:
			return mapiWords(3)
		default:
			return mapiWords(4)
		}
	case 0x30050003:
		return mapiWords(uint32(object.categoryDepth))
	case 0x674d0014:
		return binary.LittleEndian.AppendUint64(nil, b.tableRowInstanceID(object))
	case 0x674e0003:
		return mapiWords(0) // Scalar sort keys have one instance per object.
	case 0x0ff60102:
		return mapiBinaryProperty(binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint64(nil, b.tableRowInstanceID(object)), 0))
	}
	if object.category == nil {
		return nil
	}
	group := object.category
	switch tag {
	case 0x36020003:
		return mapiWords(uint32(group.total))
	case 0x36030003:
		return mapiWords(uint32(group.unread))
	case 0x67480014:
		return binary.LittleEndian.AppendUint64(nil, object.folder)
	}
	if tag == group.maxTag && group.max.present {
		return mapiCategoryValueWire(group.max, tag)
	}
	for group != nil && group.depth >= 0 {
		if tag>>16 == group.tag>>16 && group.value.present {
			if tag == group.tag || (uint16(tag) == 0x001e || uint16(tag) == 0x001f) &&
				(uint16(group.tag) == 0x001e || uint16(group.tag) == 0x001f) {
				return mapiCategoryValueWire(group.value, tag)
			}
		}
		group = group.parent
	}
	return nil
}

func mapiCategoryValueWire(value mapiSortValue, tag uint32) []byte {
	if uint16(tag) == 0x001e {
		r := mapiReader{data: value.wire}
		return mapiASCII(nil, mapiDraftString(&r, true, 1252))
	}
	return value.wire
}
