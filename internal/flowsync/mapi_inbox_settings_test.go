// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

type inboxSettingsStore struct {
	*storage.Store
	rows []storage.MAPIAssociated
}

func (s inboxSettingsStore) MAPIAssociatedItems(_ context.Context, _, scope string, key uint64) ([]storage.MAPIAssociated, error) {
	if scope != associatedScope(1) {
		return nil, nil
	}
	if key == 0 {
		return s.rows, nil
	}
	for _, row := range s.rows {
		if row.Key == key {
			return []storage.MAPIAssociated{row}, nil
		}
	}
	return nil, nil
}

func (s inboxSettingsStore) MAPIAssociatedStatus(context.Context, string, string) (int, time.Time, error) {
	return len(s.rows), time.UnixMilli(4000), nil
}

func inboxSettingsRow(t *testing.T, key uint64, stamp int64, extra map[uint32][]byte) storage.MAPIAssociated {
	t.Helper()
	class := mapiUnicode(nil, "IPM.Configuration.MessageListSettings")
	props := map[uint32][]byte{0x001a001f: class, 0x0e1d001f: class, 0x7c060003: mapiWords(0),
		0x00170003: mapiWords(1), 0x00360003: mapiWords(0), 0x003d001f: mapiUnicode(nil, ""), 0x0e070003: mapiWords(0x49),
		0x0e1f000b: {1}, 0x30070040: mapiFileTime(time.UnixMilli(stamp)), 0x300b0102: mapiBinaryProperty(bytes.Repeat([]byte{byte(key)}, 16)), 0x3ffa001f: mapiUnicode(nil, "Synthetic tester")}
	for tag, val := range extra {
		props[tag] = val
	}
	raw, err := json.Marshal(props)
	if err != nil {
		t.Fatal(err)
	}
	return storage.MAPIAssociated{Key: key, Counter: 100 + key, Initial: true, Modified: stamp, Values: raw, Lineage: append([]byte{20}, bytes.Repeat([]byte{byte(key)}, 20)...)}
}

func (s inboxSettingsStore) MAPIMailboxStatus(context.Context, string, string) (time.Time, uint64, error) {
	return time.UnixMilli(3000), 17, nil
}

func TestMAPIInboxSettingsReconciliation(t *testing.T) {
	ctx := t.Context()
	rows := []storage.MAPIAssociated{inboxSettingsRow(t, 4, 3000, nil), inboxSettingsRow(t, 2, 1000, nil), inboxSettingsRow(t, 1, 2000, nil), inboxSettingsRow(t, 3, 4000, nil), inboxSettingsRow(t, 5, 2000, map[uint32][]byte{0x001a001f: mapiUnicode(nil, "IPM.ExtendedRule.Message")})}
	before, _ := json.Marshal(rows)
	folder := mapiFolder{fid: 1, kind: kindMail}
	b := mapiROPBatch{store: inboxSettingsStore{rows: rows}, user: &storage.User{ID: "test"}}
	b.tree = &mapiFolderTree{folders: map[uint64]mapiFolder{1: folder}}
	b.tree.special[4] = 1
	got, ok := b.associatedRows(ctx, mapiObject{folder: 1, faiTable: true})
	if !ok || len(got) != 2 || got[0].associated.key != 2 || got[1].associated.key != 5 {
		t.Errorf("table returned %d rows", len(got))
	}
	if n, _, ok := b.associatedStatus(ctx, 1); !ok || n != 2 {
		t.Errorf("folder count %d", n)
	}
	inbox := folder
	inbox.mailbox = "INBOX"
	if got := b.folderSyncProperty(ctx, inbox, mapiLocalCommitTimeMax); !bytes.Equal(got, mapiFileTime(time.UnixMilli(4000))) {
		t.Errorf("missing settings commit time: %x", got)
	}
	if got := b.folderSyncProperty(ctx, inbox, mapiDeletedCountTotal); !bytes.Equal(got, mapiWords(17)) {
		t.Error("changed mail deletion count")
	}
	direct := &mapiSyncSnapshot{state: mapiSyncState{}}
	if code := b.mergePropertyItems(ctx, folder, &mapiSyncContext{flags: mapiSyncAssociated, explicitMIDs: true}, direct, false); code != 0 || len(direct.changes) != len(rows) {
		t.Error("explicit MID copy lost access to a settings object")
	}
	sync := func(flags uint16, initial mapiSyncState) *mapiSyncSnapshot {
		t.Helper()
		snap := &mapiSyncSnapshot{state: mapiSyncState{}}
		if flags&mapiSyncNormal == 0 || flags&mapiSyncNoDelete != 0 {
			snap.state[mapiSyncGiven] = initial[mapiSyncGiven]
		} else {
			snap.deleted = initial[mapiSyncGiven].minus(nil)
		}
		s := &mapiSyncContext{kind: mapiSyncContents, flags: flags, initial: initial, send: 9}
		if code := b.mergePropertyItems(ctx, folder, s, snap, false); code != 0 {
			t.Fatal(code)
		}
		return snap
	}
	full := sync(mapiSyncAssociated, nil)
	if len(full.changes) != 2 || len(full.deleted) != 0 || !slices.Equal(full.state[mapiSyncGiven], mapiIDSet{{2, 2}, {5, 5}}) {
		t.Errorf("initial sync %d %v", len(full.changes), full.state)
	}
	stale := mapiSyncState{mapiSyncGiven: {{1, 5}, {9, 9}}, mapiSyncSeenFAI: {{101, 105}}}
	for _, flags := range []uint16{mapiSyncAssociated, mapiSyncAssociated | mapiSyncNormal} {
		delta := sync(flags, stale)
		if !slices.Equal(delta.outOfScope, mapiIDSet{{1, 1}, {3, 4}}) || delta.state[mapiSyncGiven].has(3) || !delta.state[mapiSyncGiven].has(2) {
			t.Errorf("delta %x %v %v", flags, delta.outOfScope, delta.state)
		}
		if flags == mapiSyncAssociated {
			if !delta.state[mapiSyncGiven].has(9) || len(delta.deleted) != 0 {
				t.Error("FAI-only pass touched unrelated mail")
			}
		} else if !slices.Equal(delta.deleted, mapiIDSet{{9, 9}}) {
			t.Errorf("combined pass misclassified deletes: %v", delta.deleted)
		}
		if len(delta.changes) != 0 {
			t.Error("repeated a known CN")
		}
		next := sync(flags, delta.state)
		if len(next.deleted) != 0 || len(next.outOfScope) != 0 || len(next.changes) != 0 {
			t.Error("repeating delta")
		}
	}
	for _, flags := range []uint16{mapiSyncNormal, mapiSyncAssociated | mapiSyncNoDelete,
		mapiSyncAssociated | mapiSyncIgnoreScope, mapiSyncAssociated | mapiSyncNormal | mapiSyncIgnoreScope,
		mapiSyncAssociated | mapiSyncNormal | mapiSyncNoDelete} {
		snap := sync(flags, stale)
		if snap.deleted.has(1) || len(snap.outOfScope) != 0 || !snap.state[mapiSyncGiven].has(1) || len(snap.changes) != 0 {
			t.Errorf("unexpected cleanup %x", flags)
		}
		if snap.deleted.has(9) != (flags&mapiSyncNormal != 0 && flags&mapiSyncNoDelete == 0) {
			t.Errorf("wrong delete for normal mail %x", flags)
		}
	}
	partial := sync(mapiSyncAssociated, mapiSyncState{mapiSyncGiven: {{3, 3}}})
	if !slices.Equal(partial.outOfScope, mapiIDSet{{3, 3}}) || len(partial.deleted) != 0 ||
		len(partial.changes) != 2 || mapiGlobalCounter(partial.changes[0].objectID) != 2 {
		t.Errorf("partial checkpoint %v", partial.outOfScope)
	}
	after, _ := json.Marshal(rows)
	if !bytes.Equal(before, after) {
		t.Error("stored rows mutated")
	}
	b.tree.special[4] = 7
	if got := sync(mapiSyncAssociated, nil); len(got.changes) != len(rows) {
		t.Error("outside Inbox")
	}
}

func TestMAPIInboxSettingsPreservePayload(t *testing.T) {
	b := mapiROPBatch{}
	b.tree = &mapiFolderTree{folders: map[uint64]mapiFolder{1: {fid: 1}}}
	b.tree.special[4] = 1
	rows := []storage.MAPIAssociated{
		inboxSettingsRow(t, 5, 200, nil), inboxSettingsRow(t, 4, 200, nil),
		inboxSettingsRow(t, 6, 300, map[uint32][]byte{0x7c070102: mapiBinaryProperty([]byte("dictionary"))}),
		inboxSettingsRow(t, 7, 320, map[uint32][]byte{0x7c060003: mapiWords(8)}),
		inboxSettingsRow(t, 8, 340, map[uint32][]byte{0x90010102: mapiBinaryProperty([]byte("custom"))}),
		inboxSettingsRow(t, 9, 360, map[uint32][]byte{0x7c080102: mapiBinaryProperty([]byte("xml"))}),
		inboxSettingsRow(t, 10, 380, map[uint32][]byte{0x7c090102: mapiBinaryProperty([]byte("data"))}),
	}
	if s := b.inboxSettings(1, rows[:2]); s.keep != 4 || s.count != 1 || !s.redundant.has(5) {
		t.Fatalf("ambiguous time: %+v", s)
	}
	rows[1].Modified = 480
	if s := b.inboxSettings(1, rows[:2]); s.keep != 4 {
		t.Fatal("resaving the same empty settings resurrected a hidden MID")
	}
	if s := b.inboxSettings(1, rows); s.count != 2 || !s.redundant.has(4) || !s.redundant.has(5) || s.keep != 0 {
		t.Fatalf("payload hidden: %+v", s)
	}
	b.tree.folders[1] = mapiFolder{fid: 1, shared: true}
	if s := b.inboxSettings(1, rows); s.count != 0 {
		t.Fatal("shared mailbox")
	}
}

func TestMAPIInboxSettingsCopyMatchesRead(t *testing.T) {
	const tag = 0x0e0b0102
	b := mapiROPBatch{}
	for _, payload := range [][]byte{nil, {}, {1, 2, 3}} {
		values := map[uint32][]byte{0x001a001f: mapiUnicode(nil, listSettingsClass)}
		if payload != nil {
			values[tag] = mapiBinaryProperty(payload)
		}
		view := associatedEdit{values: values}
		read := view.property(tag)
		for _, filter := range []mapiSyncContext{{}, {tags: []uint32{tag}}, {flags: mapiSyncOnly, tags: []uint32{tag}}, {flags: mapiSyncOnly, tags: []uint32{0x001a001f}}} {
			var fx mapiFastFragment
			if !b.transferProperties(t.Context(), &fx, &filter, values, 9, true) {
				t.Fatal("transfer failed")
			}
			want := 0
			if filter.includes(tag) {
				want = 1
				if len(read) < 2 || !bytes.Contains(fx.data, append(mapiWords(tag, uint32(len(read)-2)), read[2:]...)) {
					t.Fatal("missing or inconsistent value")
				}
			}
			if bytes.Count(fx.data, mapiWords(tag)) != want {
				t.Fatal("duplicate or excluded value")
			}
			if _, ok := values[tag]; ok != (payload != nil) {
				t.Fatal("read mutated properties")
			}
		}
	}
}

func TestMAPIInboxSettingsCopyScope(t *testing.T) {
	b := mapiROPBatch{}
	for _, inbox := range []bool{false, true} {
		var fx mapiFastFragment
		bag := map[uint32][]byte{0x001a001e: append([]byte(listSettingsClass), 0)}
		if !b.transferProperties(t.Context(), &fx, &mapiSyncContext{}, bag, 9, inbox) ||
			bytes.Contains(fx.data, mapiWords(0x0e0b0102, 0)) != inbox {
			t.Fatalf("wrong String8 property scope: inboxFAI=%t", inbox)
		}
	}
}
