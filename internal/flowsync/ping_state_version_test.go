package flowsync

import (
	"context"
	"errors"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

type pingVersionSpy struct {
	*quietCalendarSpy
	fullReads, versionReads int
	metadataError           bool
	afterPayload            func()
}

func (s *pingVersionSpy) FlowSyncStateVersion(ctx context.Context, user, client, collection string) (string, error) {
	s.versionReads++
	if s.metadataError {
		return "", errors.New("version unavailable")
	}
	return s.Driver.(storage.FlowSyncStateVersionReader).FlowSyncStateVersion(ctx, user, client, collection)
}
func (s *pingVersionSpy) FlowSyncStateWithVersion(ctx context.Context, user, client, collection string) (string, string, error) {
	s.fullReads++
	raw, v, e := s.Driver.(storage.FlowSyncStateVersionReader).FlowSyncStateWithVersion(ctx, user, client, collection)
	if s.afterPayload != nil {
		hook := s.afterPayload
		s.afterPayload = nil
		hook()
	}
	return raw, v, e
}

func TestQuietPingStateVersionSkipsPayloadAndPreservesConcurrentSync(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx, h, u, dev, id, state := quietCalendarFixture(t, driver, 10)
			base := h.store
			s := &pingVersionSpy{quietCalendarSpy: &quietCalendarSpy{Driver: base, reader: base.(storage.CalendarPingRevisionReader)}}
			h.store = s
			proofs := map[string]calendarPingProof{}
			check := func(changed bool) {
				t.Helper()
				got, e := h.pingCollectionChanged(ctx, u, dev, id, proofs)
				if e != nil || got != changed {
					t.Fatal(got, changed, e)
				}
			}
			check(false)
			check(false)
			check(false)
			if s.fullReads != 1 || s.scans != 1 || s.versionReads < 3 {
				t.Fatal("quiet polls loaded payload", s.fullReads, s.scans, s.versionReads)
			}
			// Replay/partial-window state is real even when calendar data has not changed.
			state.Response = "changed replay response"
			if e := saveCollectionState(ctx, base, u.ID, dev.ID, id, state); e != nil {
				t.Fatal(e)
			}
			check(false)
			if s.fullReads != 2 || s.scans != 2 {
				t.Fatal("replay update skipped full path")
			}
			// A concurrent Sync after the atomic payload read must prevent publishing
			// the old payload's proof under the newer version.
			delete(proofs, id)
			s.afterPayload = func() {
				state.Key = "new-window"
				state.Items = map[string]string{}
				if e := saveCollectionState(ctx, base, u.ID, dev.ID, id, state); e != nil {
					t.Fatal(e)
				}
			}
			check(false)
			if len(proofs) != 0 {
				t.Fatal("concurrent Sync accepted old ACK proof")
			}
			check(true)
			// Metadata failure must reconstruct and validate the ordinary payload.
			items, _, snapshotErr := h.collectionSnapshot(ctx, u, id, collectionState{})
			if snapshotErr != nil {
				t.Fatal(snapshotErr)
			}
			state.Items = items
			if e := saveCollectionState(ctx, base, u.ID, dev.ID, id, state); e != nil {
				t.Fatal(e)
			}
			s.metadataError = true
			check(false)
			before := s.fullReads
			check(false)
			if s.fullReads <= before {
				t.Fatal("unavailable metadata skipped payload validation")
			}
		})
	}
}

func TestQuietPingStateVersionDetectsBlobCorruption(t *testing.T) {
	ctx, h, u, dev, id, _ := quietCalendarFixture(t, "sqlite", 100)
	s := &pingVersionSpy{quietCalendarSpy: &quietCalendarSpy{Driver: h.store, reader: h.store.(storage.CalendarPingRevisionReader)}}
	h.store = s
	proofs := map[string]calendarPingProof{}
	if changed, e := h.pingCollectionChanged(ctx, u, dev, id, proofs); e != nil || changed {
		t.Fatal(changed, e)
	}
	var blob string
	if e := s.DB().QueryRowContext(ctx, `SELECT snapshot_id FROM flowsync_states WHERE user_id=? AND client_id=? AND collection_id=?`, u.ID, dev.ID, id).Scan(&blob); e != nil || blob == "" {
		t.Fatal("not a compact fixture", blob, e)
	}
	if _, e := s.DB().ExecContext(ctx, `UPDATE flowsync_state_blobs SET data=? WHERE id=?`, []byte("invalid gzip"), blob); e != nil {
		t.Fatal(e)
	}
	_, e := h.pingCollectionChanged(ctx, u, dev, id, proofs)
	var stateErr *pingStateReadError
	if !errors.As(e, &stateErr) {
		t.Fatal("blob corruption remained quiet", e)
	}
}

func TestQuietPingStateCompactionKeepsCalendarProof(t *testing.T) {
	ctx, h, u, dev, id, _ := quietCalendarFixture(t, "sqlite", 100)
	raw, e := h.store.GetFlowSyncState(ctx, u.ID, dev.ID, id)
	if e != nil {
		t.Fatal(e)
	}
	// Install a valid inline legacy representation without changing its bytes.
	if _, e = h.store.DB().ExecContext(ctx, `UPDATE flowsync_states SET state=?,snapshot_id=NULL,response_id=NULL WHERE user_id=? AND client_id=? AND collection_id=?`, raw, u.ID, dev.ID, id); e != nil {
		t.Fatal(e)
	}
	s := &pingVersionSpy{quietCalendarSpy: &quietCalendarSpy{Driver: h.store, reader: h.store.(storage.CalendarPingRevisionReader)}}
	h.store = s
	proofs := map[string]calendarPingProof{}
	if got, e := h.pingCollectionChanged(ctx, u, dev, id, proofs); e != nil || got {
		t.Fatal(got, e)
	}
	if _, e = s.Driver.(*storage.Store).CompactSyncStates(ctx, nil); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		if got, e := h.pingCollectionChanged(ctx, u, dev, id, proofs); e != nil || got {
			t.Fatal(got, e)
		}
	}
	if s.scans != 1 || s.fullReads != 2 {
		t.Fatal("compaction rebuilt calendar or kept decoding", s.scans, s.fullReads)
	}
	final, e := h.store.GetFlowSyncState(ctx, u.ID, dev.ID, id)
	if e != nil || final != raw {
		t.Fatal("compaction changed state", e)
	}
}
