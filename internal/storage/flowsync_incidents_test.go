// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
)

func TestSyncIncidents(t *testing.T) {
	configs := []config.StorageConfig{{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "incidents.db")}}}
	if pg := bookingPostgresConfig(t); pg != nil {
		configs = append(configs, *pg)
	}
	for _, cfg := range configs {
		t.Run(cfg.Driver, func(t *testing.T) {
			s, alice, bob := syncCompactFixture(t, cfg)
			ctx := t.Context()
			start := time.Now().UTC().Truncate(time.Second)
			event := func(minute int, failed bool) FlowDiagnostic {
				r := FlowSyncResult{Key: "stream", Client: "Outlook", Protocol: "ews", Command: "SyncFolderItems", Folder: "inbox", Failed: failed}
				return FlowDiagnostic{UserID: alice.ID, RequestID: NewID(), At: start.Add(time.Duration(minute) * time.Minute), Sync: []FlowSyncResult{r}}
			}
			write := func(events ...FlowDiagnostic) {
				t.Helper()
				if err := s.WriteFlowDiagnostics(ctx, events, start); err != nil {
					t.Fatal(err)
				}
			}
			check := func(failures, since, last int) {
				t.Helper()
				active, err := s.SyncIncidents(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if failures == 0 && len(active) == 0 {
					return
				}
				if len(active) != 1 {
					t.Fatalf("expected %d failures, active: %+v", failures, active)
				}
				want := SyncIncident{Key: "stream", UserID: alice.ID, Email: alice.Email, Client: "Outlook", Protocol: "ews", Command: "SyncFolderItems", Folder: "inbox", Failures: failures, Since: event(since, false).At, Last: event(last, false).At}
				if active[0] != want {
					t.Fatalf("got %+v, want %+v", active[0], want)
				}
			}
			count := func(want int) {
				t.Helper()
				var n int
				if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM flowsync_incidents`).Scan(&n); err != nil || n != want {
					t.Fatalf("state rows=%d, want %d, err=%v", n, want, err)
				}
			}
			// Success on a healthy account needs no persistent state. An
			// account removed before flush must not block other diagnostics.
			missing := event(0, true)
			missing.UserID = NewID()
			write(event(0, false), missing)
			count(0)
			first, second, third := event(1, true), event(2, true), event(3, true)
			write(second, first, first)
			write(second)
			check(0, 0, 0)
			write(third, event(4, false), event(5, true))
			check(0, 0, 0)
			// Minutes 5, 16, 22 do not qualify. 16, 22, 31 do.
			w1, w2, w3 := event(16, true), event(22, true), event(31, true)
			write(w1, w2)
			check(0, 0, 0)
			write(w3)
			write(w1, w2, w3)
			check(3, 16, 31)
			other := event(33, false)
			other.UserID = bob.ID
			write(other)
			check(3, 16, 31)

			// Prune old diagnostics, then retry their original IDs. Recovery
			// and failures older than the last observation must not apply.
			var burst []FlowDiagnostic
			for range FlowDiagnosticLimit + 5 {
				burst = append(burst, FlowDiagnostic{RequestID: NewID(), UserID: alice.ID, At: event(34, false).At})
			}
			write(burst...)
			write(first, second, third, event(30, false), w3)
			check(3, 16, 31)
			if err := s.PurgeFlowDiagnostics(ctx, start.Add(48*time.Hour)); err != nil {
				t.Fatal(err)
			}
			check(3, 16, 31)
			write(event(3000, true))
			check(4, 16, 3000)
			write(event(3001, false))
			write(w1, w2, w3)
			check(0, 0, 0)

			// Roll back both the diagnostic and incident if the latter fails.
			batch := []FlowDiagnostic{event(3002, true), event(3003, true), event(3004, true)}
			restore := failCalendarWrite(t, s, "flowsync_incidents", "INSERT", "")
			if err := s.WriteFlowDiagnostics(ctx, batch, start); err == nil {
				t.Fatal("expected write error")
			}
			restore()
			check(0, 0, 0)
			write(batch...)
			check(3, 3002, 3004)

			// A noisy client cannot evict an active incident.
			for j := range 4 {
				var noise []FlowDiagnostic
				for n := range FlowDiagnosticBatch {
					e := event(3005+j, true)
					e.Sync[0].Key = "noise" + strconv.Itoa(j*FlowDiagnosticBatch+n)
					noise = append(noise, e)
				}
				write(noise...)
			}
			count(syncStreamLimit)
			check(3, 3002, 3004)
			if err := s.PurgeFlowDiagnostics(ctx, start.Add(72*time.Hour)); err != nil {
				t.Fatal(err)
			}
			count(1)
			if err := s.DeleteUser(ctx, alice.ID); err != nil {
				t.Fatal(err)
			}
			count(0)
			check(0, 0, 0)
		})
	}
}
