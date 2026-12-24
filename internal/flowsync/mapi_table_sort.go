// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"math"
	"slices"
	"strings"
)

const (
	mapiMaxSortKeys   = 16
	mapiMaxSortedRows = 20_000
)

type mapiSortKey struct {
	tag        uint32
	descending bool
}

func (b *mapiROPBatch) sortTable(ctx context.Context, r *mapiReader, handle uint32, index int, object mapiObject) []byte {
	flags, count, categories, expanded := r.number(1), int(r.number(2)), r.number(2), r.number(2)
	data := r.take(count * 5)
	if r.bad {
		return nil
	}
	reply := func(status uint32) []byte { return mapiROPResult(ropSortTable, index, status) }
	if !object.kind.isTable() {
		return reply(mapiInvalidObject)
	}
	if !b.folderAllowed(ctx, b.tree.folders[object.folder]) {
		return reply(mapiAccessDenied)
	}
	if flags&^3 != 0 || count > mapiMaxSortKeys || categories > uint64(count) || expanded > categories {
		return reply(mapiInvalidParameter)
	}
	if categories != 0 && object.kind != mapiContentsObject {
		return reply(mapiNotSupported)
	}
	keys := make([]mapiSortKey, 0, count)
	var aggregate *mapiSortKey
	for len(data) != 0 {
		tag := binary.LittleEndian.Uint32(data)
		order := data[4]
		data = data[5:]
		if order > 1 && (order != 4 || categories == 0 || len(keys) != int(categories) || aggregate != nil) {
			return reply(mapiInvalidParameter)
		}
		switch uint16(tag) {
		case 0x0002, 0x0003, 0x0004, 0x0005, 0x0006, 0x0007, 0x000b, 0x0014, 0x001e, 0x001f, 0x0040, 0x0102:
		default:
			return reply(mapiNotSupported)
		}
		if (uint64(len(keys)) < categories || order == 4) && !mapiTableSortProperty(tag) {
			return reply(mapiNotSupported)
		}
		if order == 4 {
			aggregate = &mapiSortKey{tag: tag}
			continue
		}
		keys = append(keys, mapiSortKey{tag, order == 1})
	}
	object.sort, object.categories, object.position = keys, nil, 0
	if categories != 0 {
		object.categories = &mapiCategories{levels: int(categories), expanded: int(expanded), aggregate: aggregate}
		object.categories.signature = b.categorySignature(object)
		if trace := traceRequestFromContext(ctx); trace != nil && len(trace.MAPITableCategories) < 8 {
			trace.MAPITableCategories = append(trace.MAPITableCategories, int(categories))
		}
	}
	b.handles[handle] = object
	return append(reply(0), 0) // TBLSTAT_COMPLETE.
}

type mapiSortedRow struct {
	object mapiObject
	keys   []mapiSortValue
	max    mapiSortValue
}

type mapiSortValue struct {
	present  bool
	text     string
	number   int64
	fraction float64
	wire     []byte
}

func (b *mapiROPBatch) sortedTablePage(ctx context.Context, table mapiObject, count int, forward bool) ([]mapiObject, int, int, bool) {
	sorted, ok := b.sortedTableRows(ctx, table)
	if !ok {
		return nil, 0, 0, false
	}
	return mapiTableRowsPage(sorted, table.position, count, forward)
}

func mapiTableRowsPage(rows []mapiObject, position, count int, forward bool) ([]mapiObject, int, int, bool) {
	position = min(position, len(rows))
	low, high := mapiPageBounds(position, count, forward, len(rows))
	out := slices.Clone(rows[low:high])
	if !forward {
		slices.Reverse(out)
	}
	return out, len(rows), position, true
}

func (b *mapiROPBatch) sortedTableRows(ctx context.Context, table mapiObject) ([]mapiObject, bool) {
	if table.categories != nil {
		root, ok := b.categorizeTable(ctx, table)
		if !ok {
			return nil, false
		}
		return table.categories.visibleRows(root, table.folder), true
	}
	rows, ok := b.sortedTableSource(ctx, table)
	if !ok {
		return nil, false
	}
	out := make([]mapiObject, len(rows))
	for i, row := range rows {
		out[i] = row.object
	}
	return out, true
}

func (b *mapiROPBatch) sortedTableSource(ctx context.Context, table mapiObject) ([]mapiSortedRow, bool) {
	if table.empty {
		return nil, true
	}
	folder := b.tree.folders[table.folder]
	var source []mapiObject
	if !table.faiTable && table.kind == mapiContentsObject && folder.kind == kindMail && folder.mailbox != "" {
		total, ok := b.messageCount(ctx, table.folder)
		if !ok || total > mapiMaxSortedRows {
			return nil, false
		}
		messages, err := b.store.ListMessages(ctx, folder.mailbox)
		if err != nil || len(messages) > mapiMaxSortedRows {
			return nil, false
		}
		for _, message := range messages {
			if message.MailboxID != folder.mailbox {
				return nil, false
			}
			source = append(source, mapiObject{kind: mapiMessageObject, folder: table.folder, message: message})
		}
	} else {
		unsorted := table
		unsorted.restriction = nil
		unsorted.sort, unsorted.categories, unsorted.position = nil, nil, 0
		var total int
		var ok bool
		source, total, _, ok = b.tablePage(ctx, unsorted, mapiMaxSortedRows, true)
		if !ok || len(source) != total {
			return nil, false
		}
	}

	if table.restriction != nil {
		matched := source[:0]
		for _, obj := range source {
			if ctx.Err() != nil {
				return nil, false
			}
			if table.restriction.matches(b, ctx, obj) {
				matched = append(matched, obj)
			}
		}
		source = matched
	}
	rows := make([]mapiSortedRow, len(source))
	for i, object := range source {
		row := mapiSortedRow{object: object, keys: make([]mapiSortValue, len(table.sort))}
		for k, key := range table.sort {
			row.keys[k] = b.tableSortValue(ctx, object, key.tag)
		}
		if table.categories != nil && table.categories.aggregate != nil {
			row.max = b.tableSortValue(ctx, object, table.categories.aggregate.tag)
		}
		rows[i] = row
	}
	slices.SortStableFunc(rows, func(a, b mapiSortedRow) int {
		for i, key := range table.sort {
			order := a.keys[i].compare(b.keys[i], uint16(key.tag))
			if order != 0 {
				if key.descending {
					return -order
				}
				return order
			}
		}
		return 0
	})
	return rows, true
}

func mapiTableSortProperty(tag uint32) bool {
	// Sorting uses table metadata. It must not load MIME bodies, attachments,
	// or arbitrary computed properties from disk.
	switch tag >> 16 {
	case 0x3001, 0x3007, 0x3008, 0x001a, 0x0037, 0x0039, 0x0070, 0x0071, 0x0c1a, 0x0c1f, 0x0e04,
		0x0e06, 0x0e07, 0x0e08, 0x0e1d, 0x0e69, 0x1035, 0x3601, 0x3613, 0x5d01, 0x6748, 0x6749, 0x674a,
		0x6674, 0x6676, 0x6681, 0x6682, 0x8101, 0x8102, 0x8104, 0x8105, 0x810f, 0x811c:
		return true
	default:
		return false
	}
}

func (b *mapiROPBatch) tableSortValue(ctx context.Context, object mapiObject, tag uint32) mapiSortValue {
	if !mapiTableSortProperty(tag) {
		return mapiSortValue{}
	}
	kind := uint16(tag)
	if kind == 0x001e {
		kind = 0x001f
		tag = tag&0xffff0000 | uint32(kind)
	}
	return decodeTableValue(b.property(ctx, object, tag), kind)
}

func decodeTableValue(raw []byte, kind uint16) mapiSortValue {
	value := mapiSortValue{present: len(raw) != 0, wire: raw}
	if !value.present {
		return value
	}
	r := mapiReader{data: raw}
	switch kind {
	case 0x001e, 0x001f:
		value.text = strings.ToLower(mapiDraftString(&r, kind == 0x001f, 1252))
	case 0x000b:
		value.number = int64(r.number(1))
	case 0x0002:
		value.number = int64(int16(r.number(2)))
	case 0x0003:
		value.number = int64(int32(r.number(4)))
	case 0x0004:
		value.fraction = float64(math.Float32frombits(uint32(r.number(4))))
	case 0x0005, 0x0007:
		value.fraction = math.Float64frombits(r.number(8))
	case 0x0102:
		r.take(int(r.number(2)))
	default:
		value.number = int64(r.number(8))
	}
	value.present = !r.bad
	return value
}

func (a mapiSortValue) compare(b mapiSortValue, kind uint16) int {
	if a.present != b.present {
		if a.present {
			return 1
		}
		return -1
	}
	switch kind {
	case 0x001e, 0x001f:
		return strings.Compare(a.text, b.text)
	case 0x0004, 0x0005, 0x0007:
		return cmp.Compare(a.fraction, b.fraction)
	case 0x0102:
		return bytes.Compare(a.wire[2:], b.wire[2:])
	default:
		return cmp.Compare(a.number, b.number)
	}
}
