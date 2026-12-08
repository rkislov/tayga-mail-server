// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"slices"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

func (s *mapiDirectorySession) tableRequest(ctx context.Context, store storage.Driver, owner *storage.User, d *nspiDirectory, operation string, q nspiRequest, page uint32) []byte {
	fail := func(status uint32) []byte { return nspiWireError(operation, status, page) }
	tags := nspiDefaultColumns(q.tags, page, q.flags)
	if q.tags == nil && (operation == "QueryRows" || operation == "SeekEntries") {
		tags = []uint32{0xfffd0003, 0x0ffe0003, 0x39000003, 0x3001001e, 0x3a1a001e, 0x3a18001e, 0x3a19001e}
	}
	stat := q.stat
	if operation == "ResolveNames" {
		return s.resolveNames(ctx, store, d, q.names, tags, page)
	}
	if operation == "GetMatches" && q.filter == nil {
		entries, status := s.propertyEntries(ctx, store, owner, d, stat, q.hasNamedProperty)
		if status != 0 {
			return fail(status)
		}
		return s.matches(ctx, store, q, page, tags, entries)
	}
	var entries []nspiEntry
	var status uint32
	if operation == "ResortRestriction" {
		if q.mids == nil {
			return fail(mapiInvalidParameter)
		}
		for _, mid := range q.mids {
			if entry, found := d.byKey[s.byMID[mid]]; found {
				entries = append(entries, entry)
			}
		}
	} else {
		entries, status = s.entriesFor(d, q.mids, stat.sortLocale)
	}
	if status != 0 {
		return fail(status)
	}
	switch operation {
	case "CompareMIds":
		first := s.indexOf(entries, q.mid)
		second := s.indexOf(entries, q.otherMID)
		if first < 0 || second < 0 {
			return fail(mapiCallFailed)
		}
		return mapiWords(0, 0, uint32(int32(first-second)), 0)
	case "ResortRestriction":
		nspiSort(entries, stat.sortLocale)
		ids, status := s.entryMIDs(entries)
		if status != 0 {
			return fail(status)
		}
		stat.total = uint32(len(entries))
		if !slices.Contains(ids, stat.current) {
			stat.current, stat.position = 0, 0
		}
		return nspiAppendAux(nspiAppendOptionalUint32s(nspiAppendStat(mapiWords(0, 0), stat), ids))
	case "UpdateStat":
		pos, delta, status := s.position(stat, entries, true)
		if status != 0 {
			return fail(status)
		}
		if status = s.setPosition(stat, entries, pos); status != 0 {
			return fail(status)
		}
		out := nspiAppendStat(mapiWords(0, 0), stat)
		if q.wantDelta {
			out = binary.LittleEndian.AppendUint32(append(out, 0xff), uint32(int32(delta)))
		} else {
			out = append(out, 0)
		}
		return nspiAppendAux(out)
	case "QueryRows":
		if q.mids != nil && q.count == 0 {
			return fail(mapiInvalidParameter)
		}
		pos := 0
		if q.mids == nil {
			pos, _, status = s.position(stat, entries, false)
			if status != 0 {
				return fail(status)
			}
		}
		count := int(min(q.count, nspiMaxRows, uint32(len(entries)-pos)))
		rows := s.rows(ctx, store, entries[pos:pos+count], tags, page, q.flags)
		if q.mids == nil {
			if status = s.setPosition(stat, entries, pos+len(rows)); status != 0 {
				return fail(status)
			}
		}
		if count == 0 && q.count != 0 {
			rows = s.rows(ctx, store, make([]nspiEntry, min(q.count, nspiMaxRows)), tags, page, q.flags)
		}
		return nspiAppendAux(nspiAppendRows(nspiAppendStat(mapiWords(0, 0), stat), tags, rows))
	case "SeekEntries":
		target, ok := nspiText(q.target, page)
		if !ok || q.target.tag>>16 != 0x3001 || stat.sort != 0 {
			return fail(mapiCallFailed)
		}
		collator := nspiCollator(stat.sortLocale)
		pos := slices.IndexFunc(entries, func(entry nspiEntry) bool { return collator.CompareString(entry.name(), target) >= 0 })
		if pos < 0 {
			return fail(mapiNotFound)
		}
		if status = s.setPosition(stat, entries, pos); status != 0 {
			return fail(status)
		}
		rows := s.rows(ctx, store, entries[pos:min(pos+nspiMaxRows, len(entries))], tags, page, 0)
		return nspiAppendAux(nspiAppendRows(nspiAppendStat(mapiWords(0, 0), stat), tags, rows))
	case "GetMatches":
		if q.hasNamedProperty {
			return fail(mapiNotSupported)
		}
		return s.matches(ctx, store, q, page, tags, entries)
	}
	return fail(mapiNotSupported)
}

func (s *mapiDirectorySession) indexOf(entries []nspiEntry, mid uint32) int {
	key := s.byMID[mid]
	return slices.IndexFunc(entries, func(entry nspiEntry) bool { return entry.key() == key })
}
func (s *mapiDirectorySession) entryMIDs(entries []nspiEntry) ([]uint32, uint32) {
	ids := make([]uint32, len(entries))
	for i, entry := range entries {
		ids[i] = s.mid(entry.key())
		if ids[i] == 0 {
			return nil, nspiTableTooBig
		}
	}
	return ids, 0
}

func (s *mapiDirectorySession) matches(ctx context.Context, store storage.Driver, q nspiRequest, page uint32, tags []uint32, entries []nspiEntry) []byte {
	if q.filter != nil && !q.filter.supported() {
		return nspiWireError("GetMatches", nspiTooComplex, page)
	}
	limit := int(min(q.count, nspiMaxRows))
	found := make([]nspiEntry, 0, min(limit, len(entries)))
	for _, entry := range entries {
		if q.filter == nil || q.filter.matches(s, ctx, store, entry, page) {
			if len(found) == limit {
				return nspiWireError("GetMatches", nspiTableTooBig, page)
			}
			found = append(found, entry)
		}
	}
	var rows [][]byte
	if q.tags != nil {
		rows = s.rows(ctx, store, found, tags, page, 0)
		if len(rows) != len(found) {
			return nspiWireError("GetMatches", nspiTableTooBig, page)
		}
	}
	ids, status := s.entryMIDs(found)
	if status != 0 {
		return nspiWireError("GetMatches", status, page)
	}
	q.stat.container = q.stat.current
	out := nspiAppendStat(mapiWords(0, 0), q.stat)
	return nspiAppendAux(nspiAppendRows(nspiAppendOptionalUint32s(out, ids), tags, rows))
}

func (s *mapiDirectorySession) resolveNames(ctx context.Context, store storage.Driver, d *nspiDirectory, names []string, tags []uint32, page uint32) []byte {
	ids := make([]uint32, len(names))
	resolved := make([]nspiEntry, 0, len(names))
	for i, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if exact, ok := d.exact(name); ok {
			ids[i] = 2
			resolved = append(resolved, exact)
			continue
		}
		needle := strings.ToLower(name)
		var unique nspiEntry
		for _, entry := range d.entries {
			if strings.Contains(strings.ToLower(entry.name()), needle) || strings.HasPrefix(strings.ToLower(entry.email()), needle) {
				if ids[i] == 2 {
					ids[i] = 1
					break
				}
				ids[i], unique = 2, entry
			}
		}
		if ids[i] == 2 {
			resolved = append(resolved, unique)
		}
	}
	rows := s.rows(ctx, store, resolved, tags, page, 0)
	if len(rows) != len(resolved) {
		return nspiWireError("ResolveNames", nspiTableTooBig, page)
	}
	out := nspiAppendOptionalUint32s(mapiWords(0, 0, page), ids)
	return nspiAppendAux(nspiAppendRows(out, tags, rows))
}

func nspiText(value nspiTaggedValue, page uint32) (string, bool) {
	r := mapiReader{data: value.value}
	if r.number(1) == 0 {
		return "", false
	}
	var text string
	switch uint16(value.tag) {
	case 0x001f:
		text = nspiReadUnicode(&r)
	case 0x001e:
		text = mapiDraftString(&r, false, uint16(page))
	default:
		return "", false
	}
	return text, !r.bad && len(r.data) == 0
}
