// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"maps"
	"slices"

	"github.com/google/uuid"
)

var mapiPropertySetAddress = uuid.MustParse("00062004-0000-0000-c000-000000000046")
var mapiPropertySetAppointment = uuid.MustParse("00062002-0000-0000-c000-000000000046")
var mapiPropertySetCommon = uuid.MustParse("00062008-0000-0000-c000-000000000046")
var mapiPropertySetNote = uuid.MustParse("0006200e-0000-0000-c000-000000000046")
var mapiPropertySetTask = uuid.MustParse("00062003-0000-0000-c000-000000000046")
var mapiInternetHeaders = uuid.MustParse("00020386-0000-0000-c000-000000000046")
var mapiPropertySetStandard = uuid.MustParse("00020328-0000-0000-c000-000000000046")

// These standard LIDs are distinct and immutable. Using them as the assigned
// IDs keeps the mapping stable across sessions without allocating user names.
func mapiNamedSet(id uint16) uuid.UUID {
	switch id {
	case 0x8005, 0x8080, 0x8082, 0x8083, 0x8093:
		return mapiPropertySetAddress
	case 0x8205, 0x8208, 0x820d, 0x820e, 0x8215:
		return mapiPropertySetAppointment
	case 0x8516, 0x8517:
		return mapiPropertySetCommon
	case 0x8b00:
		return mapiPropertySetNote
	case 0x8101, 0x8102, 0x8104, 0x8105, 0x810f, 0x811c:
		return mapiPropertySetTask
	default:
		return uuid.Nil
	}
}

type mapiNameStore interface {
	MAPINames(context.Context, string) (map[uint16][]byte, error)
	RegisterMAPINames(context.Context, string, map[uint16][]byte) error
}

type mapiNameTable struct {
	names   map[uint16][]byte
	ids     map[string]uint16
	pending map[uint16][]byte
	next    uint16
}

func (b *mapiROPBatch) loadNames(ctx context.Context) bool {
	if b.names != nil {
		return true
	}
	db, ok := b.store.(mapiNameStore)
	if !ok {
		return false
	}
	names, err := db.MAPINames(ctx, b.user.ID)
	if err != nil {
		return false
	}
	tab := &mapiNameTable{names: names, ids: map[string]uint16{}, next: 0x9000}
	for id, name := range names {
		// Retain the original reverse mappings, even for legacy stores with
		// two spellings of a header. Forward lookup uses the oldest ID.
		key := string(mapiCanonicalName(name))
		if prev := tab.ids[key]; prev == 0 || id < prev {
			tab.ids[key] = id
		}
	}
	b.names = tab
	return true
}

// MS-OXCPRPT 3.2.5.10. Internet field names are ASCII, stored here as
// UTF-16LE. Do not fold case in any of the other property sets.
func mapiCanonicalName(name []byte) []byte {
	if len(name) < 18 || name[0] != 1 || !bytes.Equal(name[1:17], mapiGUID(nil, mapiInternetHeaders)) {
		return name
	}
	out := bytes.Clone(name)
	for i := 18; i+1 < len(out); i += 2 {
		if out[i+1] == 0 && out[i] >= 'A' && out[i] <= 'Z' {
			out[i] += 'a' - 'A'
		}
	}
	return out
}

func (b *mapiROPBatch) resolveName(name []byte, create bool) (uint16, uint32) {
	if name[0] == 0xff {
		return 0, 0
	}
	set := name[1:17]
	if bytes.Equal(set, mapiGUID(nil, mapiPropertySetStandard)) {
		if name[0] == 0 {
			if lid := binary.LittleEndian.Uint32(name[17:]); lid < 0x8000 {
				return uint16(lid), 0
			}
		}
		return 0, 0
	}
	if name[0] == 0 {
		lid := binary.LittleEndian.Uint32(name[17:])
		if known := mapiNamedSet(uint16(lid)); lid <= 0xffff && known != uuid.Nil && bytes.Equal(set, mapiGUID(nil, known)) {
			return uint16(lid), 0
		}
	}
	t := b.names
	if id := t.ids[string(name)]; id != 0 || !create {
		return id, 0
	}
	// Keep the built-in IDs stable and bound the per-mailbox registry.
	for t.next < 0xb000 && t.names[t.next] != nil {
		t.next++
	}
	if t.next >= 0xb000 {
		return 0, mapiOutOfMemory
	}
	if t.pending == nil {
		t.pending = make(map[uint16][]byte)
	}
	t.names[t.next] = bytes.Clone(name)
	t.pending[t.next] = t.names[t.next]
	t.ids[string(name)] = t.next
	id := t.next
	t.next++
	return id, 0
}

func (tab *mapiNameTable) allIDs() []uint16 {
	ids := slices.Collect(maps.Keys(tab.names))
	for id := uint16(0x8000); id < 0x9000; id++ {
		if mapiNamedSet(id) != uuid.Nil {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func (tab *mapiNameTable) propertyName(id uint16) []byte {
	if name := tab.names[id]; name != nil {
		return name
	}
	set := mapiNamedSet(id)
	if id < 0x8000 {
		set = mapiPropertySetStandard
	}
	if set == uuid.Nil {
		return []byte{0xff} // MS-OXCPRPT 3.2.5.9, no GUID for a missing ID.
	}
	return binary.LittleEndian.AppendUint32(mapiGUID([]byte{0}, set), uint32(id))
}

const ropQueryNamedProperties = 0x5f

// MS-OXCPRPT 3.2.5.6. Use the same mailbox-scoped mapping as the two
// lookup ROPs. The response has two parallel arrays, not interleaved pairs.
func (b *mapiROPBatch) queryNamedProperties(ctx context.Context, r *mapiReader, index int, o mapiObject, budget int) ([]byte, uint32) {
	flags := r.number(1)
	var set []byte
	if r.number(1) != 0 {
		set = r.take(16)
	}
	if r.bad {
		return nil, mapiBadROP
	}
	switch o.kind {
	case mapiLogonObject:
	case mapiFolderObject, mapiMessageObject, mapiPIMObject, mapiAssociatedObject, mapiDraftObject, mapiAttachmentObject, mapiOutAttachmentObject:
		if !b.folderAllowed(ctx, b.tree.folders[o.folder]) {
			return mapiROPResult(ropQueryNamedProperties, index, mapiAccessDenied), 0
		}
	default:
		return mapiROPResult(ropQueryNamedProperties, index, mapiInvalidObject), 0
	}
	if !b.loadNames(ctx) {
		return mapiROPResult(ropQueryNamedProperties, index, mapiCallFailed), 0
	}
	out := append(mapiROPResult(ropQueryNamedProperties, index, 0), 0, 0)
	if len(out) > budget {
		return nil, mapiBufferSmall
	}
	var names []byte
	for _, id := range b.names.allIDs() {
		name := b.names.propertyName(id)
		if len(name) < 17 || name[0] > 1 {
			return mapiROPResult(ropQueryNamedProperties, index, mapiCallFailed), 0
		}
		if flags&1 != 0 && name[0] == 1 || flags&2 != 0 && name[0] == 0 || set != nil && !bytes.Equal(name[1:17], set) {
			continue
		}
		if len(out)+2+len(names)+len(name) > budget {
			return nil, mapiBufferSmall
		}
		out = binary.LittleEndian.AppendUint16(out, id)
		names = append(names, name...)
	}
	binary.LittleEndian.PutUint16(out[6:], uint16((len(out)-8)/2))
	return append(out, names...), 0
}

func (b *mapiROPBatch) idsFromNames(ctx context.Context, r *mapiReader, index int, accessible bool) []byte {
	flags := r.number(1)
	count := int(r.number(2))
	if count > mapiMaxColumns {
		r.bad = true
		return nil
	}
	names := make([][]byte, count)
	for i := range names {
		start := r.data
		kind := r.number(1)
		r.take(16)
		switch kind {
		case 0:
			r.take(4)
		case 1:
			n := int(r.number(1))
			v := r.take(n)
			if n < 2 || n%2 != 0 || len(v) != n || v[n-1] != 0 || v[n-2] != 0 {
				r.bad = true
				return nil
			}
		case 0xff:
		default:
			r.bad = true
			return nil
		}
		if r.bad {
			return nil
		}
		names[i] = mapiCanonicalName(start[:len(start)-len(r.data)])
	}
	if !accessible {
		return mapiROPResult(ropIDsFromNames, index, mapiInvalidObject)
	}
	if flags != 0 && flags != 2 {
		return mapiROPResult(ropIDsFromNames, index, mapiBadROP)
	}
	if !b.loadNames(ctx) {
		return mapiROPResult(ropIDsFromNames, index, mapiCallFailed)
	}
	ids := make([]uint16, 0, count)
	if count == 0 {
		ids = b.names.allIDs()
	} else {
		start := b.names.next
		for _, name := range names {
			id, status := b.resolveName(name, flags == 2)
			if status != 0 {
				// Roll back only mappings allocated by this ROP. Older pending
				// mappings from the same Execute must remain available.
				for key, val := range b.names.pending {
					if key >= start {
						delete(b.names.names, key)
						delete(b.names.pending, key)
						delete(b.names.ids, string(val))
					}
				}
				b.names.next = start
				return mapiROPResult(ropIDsFromNames, index, status)
			}
			ids = append(ids, id)
		}
	}
	out := binary.LittleEndian.AppendUint16(mapiROPResult(ropIDsFromNames, index, 0), uint16(len(ids)))
	for _, id := range ids {
		out = binary.LittleEndian.AppendUint16(out, id)
	}
	return out
}

func (b *mapiROPBatch) namesFromIDs(ctx context.Context, r *mapiReader, index int, accessible bool) []byte {
	count := int(r.number(2))
	if count > mapiMaxColumns {
		r.bad = true
		return nil
	}
	data := r.take(count * 2)
	if r.bad {
		return nil
	}
	if !accessible {
		return mapiROPResult(ropNamesFromIDs, index, mapiInvalidObject)
	}
	if !b.loadNames(ctx) {
		return mapiROPResult(ropNamesFromIDs, index, mapiCallFailed)
	}
	out := binary.LittleEndian.AppendUint16(mapiROPResult(ropNamesFromIDs, index, 0), uint16(count))
	for i := range count {
		id := binary.LittleEndian.Uint16(data[2*i:])
		out = append(out, b.names.propertyName(id)...)
	}
	return out
}
