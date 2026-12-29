// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

// Independent wire expectations, not a round trip through the server codec.
// MS-OXCFXICS 2.2.4.3.14, 3.2.5.9.1.1 and 3.2.5.10.
func TestMAPIConformanceFAI(t *testing.T) {
	b := mapiROPBatch{user: &storage.User{ID: "wire"}, names: &mapiNameTable{}}
	item := mapiSyncItem{objectID: mapiReplicaID(4), change: 7, modified: time.Unix(1, 0), associated: map[uint32][]byte{
		0x0037001f: {'A', 0, 0, 0},
		0x7002000a: {15, 1, 4, 128}, // PtypErrorCode is never a propValue (MS-OXCFXICS 2.2.4.3.20)
		0x670b0003: {1, 0, 0, 0},    // provider internal, never a body property
		0x70010102: {2, 0, 0x33, 0x44},
	}}
	subject := []byte{0x1f, 0, 0x37, 0, 4, 0, 0, 0, 'A', 0, 0, 0}
	view := []byte{2, 1, 1, 0x70, 2, 0, 0, 0, 0x33, 0x44}
	recip := []byte{3, 0, 0x16, 0x40, 13, 0, 0x12, 14}
	attach := []byte{3, 0, 0x16, 0x40, 13, 0, 0x13, 14}
	for _, tc := range []struct {
		name   string
		flags  uint16
		normal bool
		tags   []uint32
		parts  [][]byte
	}{
		{"all", 0x11, false, nil, [][]byte{subject, view, recip, attach}},
		{"only", 0x91, false, []uint32{0x0037001e, 0x0e13000d}, [][]byte{subject, attach}},
		{"ignore-on-fai", 0x4091, false, []uint32{0x0037001f}, [][]byte{subject, view, recip, attach}},
		{"normal-properties", 0x40a1, true, []uint32{0x70010102}, [][]byte{view}},
		{"ignore-without-only", 0x4011, false, []uint32{0x00370000, 0x0e12000d}, [][]byte{view, attach}},
		{"string8", 0x90, false, []uint32{0x0037001e}, [][]byte{{0x1e, 0, 0x37, 0, 2, 0, 0, 0, 'A', 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := item
			obj.normalMetadata = tc.normal
			s := mapiSyncContext{kind: 1, flags: tc.flags, tags: tc.tags}
			f, status := b.syncChangeFragment(context.Background(), &s, obj)
			if status != 0 {
				t.Fatalf("change status %08x", status)
			}
			// IncrSyncChg, source XID, time, change XID, one sized XID,
			// PidTagAssociated (16-bit on FastTransfer), IncrSyncMessage.
			const off = 4 + 30 + 12 + 30 + 31
			marker := []byte{11, 0, 0xaa, 0x67, 1, 0, 3, 0, 0x15, 0x40}
			if tc.normal {
				marker[4] = 0
			}
			want := append(marker, bytes.Join(tc.parts, nil)...)
			if len(f.data) < off || !bytes.Equal(f.data[off:], want) {
				t.Fatalf("change %x, expected suffix %x at %d", f.data, want, off)
			}
		})
	}
}

func TestMAPIConformanceReservedSyncFlag(t *testing.T) {
	b := mapiROPBatch{indices: make([]byte, 8)}
	r := mapiReader{data: []byte{1, 1, 1, 0x31, 0x10, 0, 0, 0, 0, 0, 0, 0, 0}}
	b.handles = map[uint32]mapiObject{}
	out := b.configureSync(&r, mapiObject{kind: mapiFolderObject})
	if len(out) != 6 || binary.LittleEndian.Uint32(out[2:]) == 0 || len(b.handles) != 0 {
		t.Fatalf("reserved bit created collector: %x", out)
	}
}

func TestMAPIConformanceColumns(t *testing.T) {
	b := mapiROPBatch{}
	b.tree = &mapiFolderTree{folders: map[uint64]mapiFolder{}}
	for _, tc := range []struct {
		kind       mapiObjectKind
		collection collectionKind
		tag        uint32
	}{
		{mapiContentsObject, kindMail, 0x0037001f},
		{mapiContentsObject, kindTasks, 0x811c000b},
		{mapiContentsObject, kindCalendar, 0x820d0040},
		{mapiContentsObject, kindContacts, 0x3a11001f},
		{mapiContentsObject, kindNotes, 0x8b000003},
		{mapiHierarchyObject, kindMail, 0x3613001f},
		{mapiAttachmentTableObject, kindMail, 0x3707001f},
		{mapiRulesTableObject, kindMail, 0x66740014},
		{mapiPermissionsTableObject, kindMail, 0x66730003},
	} {
		b.tree.folders[7] = mapiFolder{fid: 7, kind: tc.collection}
		table := mapiObject{kind: tc.kind, folder: 7, empty: true}
		buf, status := b.queryColumnsAll(t.Context(), 2, table, 1024)
		if status != 0 || len(buf) < 8 || !bytes.Equal(buf[:6], []byte{0x37, 2, 0, 0, 0, 0}) || int(binary.LittleEndian.Uint16(buf[6:]))*4 != len(buf)-8 {
			t.Fatalf("invalid table header %x / %x", buf, status)
		}
		found := false
		for i := 8; i < len(buf); i += 4 {
			found = found || binary.LittleEndian.Uint32(buf[i:]) == tc.tag
		}
		if !found {
			t.Fatalf("missing column %08x, got %x", tc.tag, buf)
		}
		if data, code := b.queryColumnsAll(t.Context(), 2, table, len(buf)-1); code != mapiBufferSmall || len(data) != 0 {
			t.Fatal("truncated columns")
		}
	}
	b.visible = map[uint64]bool{7: false}
	b.tree.folders[7] = mapiFolder{fid: 7, shared: true}
	data, _ := b.queryColumnsAll(t.Context(), 2, mapiObject{kind: mapiContentsObject, folder: 7, faiTable: true}, 1024)
	if !bytes.Equal(data, []byte{0x37, 2, 5, 0, 7, 128}) {
		t.Fatalf("shared folder column leak %x", data)
	}
}

func TestMAPIConformanceDeliveryOrder(t *testing.T) {
	b := mapiROPBatch{}
	// A stored delivery time takes priority over a much newer modification.
	initial := []mapiSyncItem{
		{objectID: 1, modified: time.Unix(100, 0), associated: map[uint32][]byte{0x0e060040: mapiFileTime(time.Unix(1, 0))}},
		{objectID: 2, modified: time.Unix(2, 0)},
		{objectID: 3, modified: time.Unix(2, 0)},
	}
	snapshot := mapiSyncSnapshot{changes: initial}
	if code := b.mergeAssociated(t.Context(), mapiFolder{shared: true}, &mapiSyncContext{extra: mapiSyncDelivery}, &snapshot); code != 0 {
		t.Fatal(code)
	}
	for i, want := range []uint64{2, 3, 1} {
		if got := snapshot.changes[i].objectID; got != want {
			t.Fatalf("item %d: got %d want %d", i, got, want)
		}
	}
}

func TestMAPIConformanceStringArrayFilter(t *testing.T) {
	s := mapiSyncContext{flags: mapiSyncOnly, tags: []uint32{0x7001101e}}
	if !s.includes(0x7001101f) || s.includes(0x7001001f) {
		t.Fatal("multi-valued String8 and Unicode must match each other only")
	}
}

// MS-OXCPRPT 3.2.5.9-10. An unknown ID must not shift the next name.
// Internet header names are case insensitive, unlike ordinary custom names.
func TestMAPIConformanceNamedProperties(t *testing.T) {
	b := mapiROPBatch{names: &mapiNameTable{names: map[uint16][]byte{}, ids: map[string]uint16{}, next: 0x9000}}
	header := func(name string) []byte {
		s := mapiUnicode(nil, name)
		return append([]byte{1, 0x86, 3, 2, 0, 0, 0, 0, 0, 0xc0, 0, 0, 0, 0, 0, 0, 0x46, byte(len(s))}, s...)
	}
	lookup := func(data []byte) []byte {
		r := mapiReader{data: append([]byte{2, 2, 0}, data...)}
		return b.idsFromNames(t.Context(), &r, 0, true)
	}
	out := lookup(append(header("X-Foo"), header("x-foo")...))
	if !bytes.Equal(out, []byte{0x56, 0, 0, 0, 0, 0, 2, 0, 0, 0x90, 0, 0x90}) || len(b.names.pending) != 1 {
		t.Fatalf("header casing %x", out)
	}
	r := mapiReader{data: []byte{2, 0, 0xfe, 0xff, 0, 0x90}}
	got := b.namesFromIDs(t.Context(), &r, 0, true)
	want := append([]byte{0x55, 0, 0, 0, 0, 0, 2, 0, 0xff}, header("x-foo")...)
	if !bytes.Equal(got, want) {
		t.Fatalf("unknown followed by name: %x", got)
	}
	b.names.next = 0xafff // one free slot, two new names
	out = lookup(append(header("X-First"), header("X-Second")...))
	if !bytes.Equal(out, []byte{0x56, 0, 14, 0, 7, 128}) || len(b.names.pending) != 1 || len(b.names.ids) != 1 || b.names.next != 0xafff {
		t.Fatalf("partial allocation on quota failure: %x", out)
	}
}
