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
		tab.ids[string(name)] = id
	}
	b.names = tab
	return true
}

func (b *mapiROPBatch) resolveName(name []byte, create bool) uint16 {
	if name[0] == 0xff {
		return 0
	}
	set := name[1:17]
	if bytes.Equal(set, mapiGUID(nil, mapiPropertySetStandard)) {
		if name[0] == 0 {
			if lid := binary.LittleEndian.Uint32(name[17:]); lid < 0x8000 {
				return uint16(lid)
			}
		}
		return 0
	}
	if name[0] == 0 {
		lid := binary.LittleEndian.Uint32(name[17:])
		if known := mapiNamedSet(uint16(lid)); lid <= 0xffff && known != uuid.Nil && bytes.Equal(set, mapiGUID(nil, known)) {
			return uint16(lid)
		}
	}
	t := b.names
	if id := t.ids[string(name)]; id != 0 || !create {
		return id
	}
	// Keep the built-in IDs stable and bound the per-mailbox registry.
	for t.next < 0xb000 && t.names[t.next] != nil {
		t.next++
	}
	if t.next >= 0xb000 {
		return 0
	}
	if t.pending == nil {
		t.pending = make(map[uint16][]byte)
	}
	t.names[t.next] = bytes.Clone(name)
	t.pending[t.next] = t.names[t.next]
	t.ids[string(name)] = t.next
	return t.next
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
		names[i] = start[:len(start)-len(r.data)]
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
		ids = slices.AppendSeq(ids, maps.Keys(b.names.names))
		for id := uint16(0x8000); id < 0x9000; id++ {
			if mapiNamedSet(id) != uuid.Nil {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
	} else {
		for _, name := range names {
			ids = append(ids, b.resolveName(name, flags == 2))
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
		if name := b.names.names[id]; name != nil {
			out = append(out, name...)
			continue
		}
		set := mapiNamedSet(id)
		if id < 0x8000 {
			set = mapiPropertySetStandard
		}
		if set == uuid.Nil {
			out = mapiGUID(append(out, 0xff), uuid.Nil)
		} else {
			out = binary.LittleEndian.AppendUint32(mapiGUID(append(out, 0), set), uint32(id))
		}
	}
	return out
}
