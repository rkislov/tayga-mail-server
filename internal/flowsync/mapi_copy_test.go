// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestMAPICopyStrings(t *testing.T) {
	narrow := []byte{'c', 'a', 'f', 0xe9, 0}
	wide := mapiUnicode(nil, "café")
	for _, tc := range []struct {
		tag     uint32
		value   []byte
		send    byte
		wantTag uint32
		want    []byte
	}{
		{0x37001f, wide, 0, 0x37001e, narrow},
		{0x37001f, wide, 2, 0x37001f, wide},
		{0x37001e, narrow, 3, 0x37001e, narrow},
		{0x37001e, narrow, 10, 0x37001f, wide},
		{0x37001e, narrow, 1, 0x37001e, narrow},
		{0x37001e, narrow, 9, 0x37001f, wide},
		{0x37101e, append(mapiWords(2), append(narrow, 0)...), 8, 0x37101f, append(mapiWords(2), append(wide, 0, 0)...)},
	} {
		tag, v, ok := mapiCopyStrings(tc.tag, tc.value, tc.send)
		if !ok || tag != tc.wantTag || !bytes.Equal(v, tc.want) {
			t.Fatalf("CopyTo(%08x, %02x): %08x %x", tc.tag, tc.send, tag, v)
		}
	}
	if _, _, ok := mapiCopyStrings(0x37101f, mapiWords(1), 0); ok {
		t.Fatal("accepted a truncated multi-value string")
	}
}

func TestMAPICopyScopeAndFlags(t *testing.T) {
	b := mapiROPBatch{indices: make([]byte, 8)}
	b.tree = &mapiFolderTree{folders: map[uint64]mapiFolder{1: {fid: 1}, 2: {fid: 2, shared: true}}}
	// The operation dispatcher has already consumed RopId, LogonId and InputHandleIndex.
	check := func(folder uint64, flags uint32, send byte, want uint32) {
		t.Helper()
		r := mapiReader{data: append(append([]byte{1, 0}, mapiWords(flags)...), send, 0, 0)}
		out := b.fastTransferCopyTo(t.Context(), &r, ropFastTransferCopyTo, mapiObject{kind: mapiAssociatedObject, folder: folder})
		if r.bad || len(r.data) != 0 || len(out) != 6 || binary.LittleEndian.Uint32(out[2:]) != want || len(b.handles) != 0 {
			t.Fatalf("invalid CopyTo opened a handle or returned wrong status: %x", out)
		}
	}
	check(2, 0, 1, mapiAccessDenied)
	check(1, 1, 1, mapiInvalidParameter)
	check(1, 0, 3, mapiInvalidObject)
	check(1, 0, 1, mapiInvalidObject)
}

func TestMAPICopyCodePages(t *testing.T) {
	b := mapiROPBatch{}
	f := mapiFastFragment{useCPID: true}
	values := map[uint32][]byte{0x0037001f: mapiUnicode(nil, "Я"), 0x3001001e: {0xe9, 0}}
	if !b.transferProperties(t.Context(), &f, &mapiSyncContext{}, values, 3, false) {
		t.Fatal("ForUpload failed")
	}
	want := []byte{0xb0, 0x84, 0x37, 0, 4, 0, 0, 0, 0x2f, 4, 0, 0, 0xe4, 0x84, 1, 0x30, 2, 0, 0, 0, 0xe9, 0}
	if !bytes.Equal(f.data, want) {
		t.Fatalf("invalid CPID stream %x", f.data)
	}
}
