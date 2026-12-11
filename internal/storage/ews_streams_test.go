// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
)

func TestEWSStreamCheckpointsAreAtomicAndScoped(t *testing.T) {
	configs := []config.StorageConfig{{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "streams.db")}}}
	if pg := bookingPostgresConfig(t); pg != nil {
		configs = append(configs, *pg)
	}
	for _, cfg := range configs {
		t.Run(cfg.Driver, func(t *testing.T) {
			ctx := t.Context()
			s, owner, other := syncCompactFixture(t, cfg)
			first, next := NewID(), NewID()
			for _, id := range []string{first, next} {
				if err := s.CreateEWSStream(ctx, owner.ID, id, []byte("old")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.ReadEWSStream(ctx, other.ID, first); !errors.Is(err, ErrNotFound) {
				t.Fatalf("foreign read: %v", err)
			}
			if err := s.DeleteEWSStream(ctx, other.ID, first); !errors.Is(err, ErrNotFound) {
				t.Fatalf("foreign delete: %v", err)
			}
			checkpoints := []EWSStreamCheckpoint{{ID: first, State: []byte("new")}, {ID: next, Version: 1}}
			if applied, err := s.AdvanceEWSStreams(ctx, owner.ID, checkpoints); err != nil || applied {
				t.Fatalf("stale stream batch applied: %t, %v", applied, err)
			}
			if saved, err := s.ReadEWSStream(ctx, owner.ID, first); err != nil || saved.Version != 0 || string(saved.State) != "old" {
				t.Fatalf("partial stream write: %+v, %v", saved, err)
			}
			checkpoints[1].Version = 0
			if applied, err := s.AdvanceEWSStreams(ctx, owner.ID, checkpoints); err != nil || !applied {
				t.Fatalf("valid stream batch failed: %t, %v", applied, err)
			}
			if saved, err := s.ReadEWSStream(ctx, owner.ID, first); err != nil || saved.Version != 1 || string(saved.State) != "new" {
				t.Fatalf("updated snapshot was not stored: %+v, %v", saved, err)
			}
			if saved, err := s.ReadEWSStream(ctx, owner.ID, next); err != nil || saved.Version != 0 || string(saved.State) != "old" {
				t.Fatalf("lease renewal rewrote a snapshot: %+v, %v", saved, err)
			}
			if _, err := s.DB().ExecContext(ctx, s.rebind(`UPDATE ews_streams SET expires_at=? WHERE id=?`),
				time.Now().Add(-time.Minute).Unix(), first); err != nil {
				t.Fatal(err)
			}
			if err := s.RestoreEWSStream(ctx, other.ID, first, []byte("foreign fallback")); !errors.Is(err, ErrEWSStreamLimit) {
				t.Fatalf("foreign restore: %v", err)
			}
			if err := s.RestoreEWSStream(ctx, owner.ID, first, []byte("fallback")); err != nil {
				t.Fatal(err)
			}
			if restored, err := s.ReadEWSStream(ctx, owner.ID, first); err != nil || restored.Version != 1 || string(restored.State) != "new" {
				t.Fatalf("expired stream must keep its own checkpoint: %+v, %v", restored, err)
			}
			if err := s.DeleteEWSStream(ctx, owner.ID, first); err != nil {
				t.Fatal(err)
			}
			if err := s.RestoreEWSStream(ctx, owner.ID, first, []byte("revoked fallback")); !errors.Is(err, ErrEWSStreamLimit) {
				t.Fatalf("revoked restore: %v", err)
			}
			missing := NewID()
			if err := s.RestoreEWSStream(ctx, owner.ID, missing, []byte("fallback")); err != nil {
				t.Fatal(err)
			}
			if restored, err := s.ReadEWSStream(ctx, owner.ID, missing); err != nil || string(restored.State) != "fallback" {
				t.Fatalf("missing stream fallback: %+v, %v", restored, err)
			}
		})
	}
}
