// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestMAPILegacyViewChangeKey(t *testing.T) {
	// Reproduce the property types of a cached Outlook list view using
	// synthetic values. Its initial PCL has a single 20-byte foreign XID.
	const class = "IPM.Configuration.MessageListSettings"
	modified := time.Date(2026, 1, 1, 0, 0, 0, 123000000, time.UTC)
	props := map[uint32][]byte{
		0x00170003: mapiWords(1), 0x001a001f: mapiUnicode(nil, class), 0x00360003: mapiWords(0),
		0x003d001f: mapiUnicode(nil, ""), 0x0e070003: mapiWords(0x49), 0x0e1d001f: mapiUnicode(nil, class),
		0x0e1f000b: {1}, 0x30070040: mapiFileTime(modified), 0x300b0102: mapiBinaryProperty(bytes.Repeat([]byte{7}, 16)),
		0x3ffa001f: mapiUnicode(nil, "Example Testname"), 0x7c060003: mapiWords(0),
	}
	raw, err := json.Marshal(props)
	if err != nil {
		t.Fatal(err)
	}
	ck := append(bytes.Repeat([]byte{0x41}, 16), 0, 0, 0, 3)
	pcl := append([]byte{20}, ck...)
	row := storage.MAPIAssociated{Key: 7, Counter: 39, Initial: true, Values: raw, Modified: modified.UnixMilli(), Lineage: pcl}
	folder := mapiFolder{fid: 1}
	b := mapiROPBatch{user: &storage.User{ID: "test"},
		indices: mapiWords(0, mapiUnusedHandle), store: mapiSubjectStore{row: row}}
	b.tree = &mapiFolderTree{folders: map[uint64]mapiFolder{1: folder}}
	obj, ok := b.associatedObject(1, 0, row, true, false)
	if !ok {
		t.Fatal("failed to open initial view")
	}
	ctx := t.Context()
	wantKey, wantPCL := mapiBinaryProperty(ck), mapiBinaryProperty(pcl)
	tags := []uint32{fxChangeKey, fxPredecessor, fxModified, 0x0e0b0102, 0x001a001f}
	want := bytes.Join([][]byte{{0}, wantKey, wantPCL, mapiFileTime(modified), {0, 0}, mapiUnicode(nil, class)}, nil)
	for range 2 {
		got := b.typedPropertyRow(ctx, obj, tags, 0, nil, nil, false)
		if !bytes.Equal(got, want) {
			t.Fatalf("GetProps returned a different version: %x", got)
		}
		r := mapiReader{data: []byte{1, 0, 0, 0x20, 0, 0, 9, 0, 0}}
		result := b.fastTransferCopyTo(ctx, &r, ropFastTransferCopyTo, obj)
		if !bytes.Equal(result, []byte{0x4d, 1, 0, 0, 0, 0}) {
			t.Fatalf("CopyTo: %x", result)
		}
		data := b.handles[b.nextHandle].copySource.data
		checkViewVersion(t, data, ck, pcl)
	}
	// The internal counter is still needed for the incremental watermark.
	state := &mapiSyncContext{kind: mapiSyncContents, flags: mapiSyncAssociated, send: 9}
	snapshot := &mapiSyncSnapshot{state: make(mapiSyncState)}
	if b.mergePropertyItems(ctx, folder, state, snapshot, false) != 0 || len(snapshot.changes) != 1 || !snapshot.state[mapiSyncSeenFAI].has(row.Counter) {
		t.Fatal("missing initial FAI or checkpoint")
	}
	fx, status := b.syncChangeFragment(ctx, state, snapshot.changes[0])
	if status != 0 {
		t.Fatal(status)
	}
	checkViewVersion(t, fx.data, ck, pcl)
	state.initial = snapshot.state
	next := &mapiSyncSnapshot{state: make(mapiSyncState)}
	if b.mergePropertyItems(ctx, folder, state, next, false) != 0 || len(next.changes) != 0 {
		t.Fatal("repeated unchanged FAI")
	}
	for _, tc := range []struct {
		name    string
		first   bool
		history []byte
	}{
		{"later direct edit", false, pcl}, {"ambiguous", true, append(bytes.Clone(pcl), append([]byte{20}, bytes.Repeat([]byte{8}, 20)...)...)},
		{"local", true, append([]byte{22}, mapiXID(b.syncReplica(), 38)...)}, {"no prior change", true, nil},
	} {
		row.Initial, row.Lineage = tc.first, tc.history
		o, ok := b.associatedObject(1, 0, row, true, false)
		if !ok || !bytes.Equal(b.property(ctx, o, fxChangeKey), mapiBinaryProperty(mapiXID(b.syncReplica(), 39))) {
			t.Fatalf("%s: inferred a foreign change", tc.name)
		}
	}
}

func checkViewVersion(t *testing.T, data, ck, pcl []byte) {
	t.Helper()
	for tag, v := range map[uint32][]byte{fxChangeKey: ck, fxPredecessor: pcl} {
		if bytes.Count(data, mapiWords(tag)) != 1 || !bytes.Contains(data, append(mapiWords(tag, uint32(len(v))), v...)) {
			t.Fatalf("incorrect FastTransfer tag %08x: %x", tag, data)
		}
	}
}

func TestMAPIAssociatedVersionHistory(t *testing.T) {
	b := mapiROPBatch{user: &storage.User{ID: "test"}}
	xid := func(id, seq byte) []byte { return append(bytes.Repeat([]byte{id}, 16), 0, 0, 0, seq) }
	history := func(keys ...[]byte) mapiPCL {
		p := make(mapiPCL)
		for _, k := range keys {
			if !p.include(k) {
				t.Fatal("invalid fixture")
			}
		}
		return p
	}
	a, c, d := xid(1, 1), xid(2, 1), xid(2, 2)
	local := mapiXID(b.syncReplica(), 7)
	seen := history(a, c)
	for _, tc := range []struct {
		name     string
		incoming mapiPCL
		want     uint32
	}{
		{"retry", history(a, c), mapiSyncIgnore},
		{"older", history(a), mapiSyncIgnore},
		{"concurrent", history(d), mapiSyncConflict},
		{"later", history(a, d), 0},
		{"invalid local namespace", history(a, d, local[:20]), mapiBadROP},
		{"future local counter", history(a, d, mapiXID(b.syncReplica(), 8)), mapiBadROP},
	} {
		if got := b.checkAssociatedHistory(tc.incoming, seen, 7); got != tc.want {
			t.Fatalf("%s: got %x want %x", tc.name, got, tc.want)
		}
	}
}
