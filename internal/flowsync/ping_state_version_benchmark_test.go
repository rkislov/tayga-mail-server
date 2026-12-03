package flowsync

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

// Hide only the state-version capability; keep calendar revisions and batched
// attachment metadata, reproducing the previous quiet Ping read path.
type previousSyncStateStore struct{ storage.Driver }

func (s previousSyncStateStore) CalendarPingRevision(ctx context.Context, u, id string) (string, error) {
	return s.Driver.(storage.CalendarPingRevisionReader).CalendarPingRevision(ctx, u, id)
}
func (s previousSyncStateStore) ReadCalendarAttachmentBatch(ctx context.Context, u string, ids []string, files bool) (map[string]storage.CalendarAttachmentBatch, error) {
	return s.Driver.(storage.CalendarAttachmentBatchReader).ReadCalendarAttachmentBatch(ctx, u, ids, files)
}

func BenchmarkQuietPingStateVersion(b *testing.B) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, tc := range []struct{ count, replay int }{{1, 0}, {1000, 0}, {1000, 128 << 10}} {
			b.Run(fmt.Sprintf("%s/%d/replay-%d", driver, tc.count, tc.replay), func(b *testing.B) {
				ctx, h, u, dev, id, state := quietCalendarFixture(b, driver, tc.count)
				if tc.replay > 0 {
					state.Key = "sync-state-large-replay-key"
					state.Response = "<Replay><Key>" + state.Key + "</Key>" + strings.Repeat("x", tc.replay) + "</Replay>"
					if e := saveCollectionState(ctx, h.store, u.ID, dev.ID, id, state); e != nil {
						b.Fatal(e)
					}
				}
				base := h.store
				for _, mode := range []string{"previous", "version"} {
					b.Run(mode, func(b *testing.B) {
						h.store = base
						if mode == "previous" {
							h.store = previousSyncStateStore{base}
						}
						proofs := map[string]calendarPingProof{}
						if got, e := h.pingCollectionChanged(ctx, u, dev, id, proofs); e != nil || got || len(proofs) != 1 {
							b.Fatal("quiet fixture invalid", got, e)
						}
						b.ReportAllocs()
						b.ResetTimer()
						for i := 0; i < b.N; i++ {
							if got, e := h.pingCollectionChanged(ctx, u, dev, id, proofs); e != nil || got {
								b.Fatal(got, e)
							}
						}
					})
				}
			})
		}
	}
}

func syncVersionBenchmarkTriggers(b *testing.B, st storage.Driver, driver string) func(bool) {
	b.Helper()
	var all []quietTrigger
	if driver == "postgres" {
		rows, e := st.DB().Query(`SELECT c.relname,t.tgname FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND NOT t.tgisinternal AND t.tgname LIKE 'tms_sync_%'`)
		if e != nil {
			b.Fatal(e)
		}
		for rows.Next() {
			var t quietTrigger
			if e = rows.Scan(&t.table, &t.name); e != nil {
				rows.Close()
				b.Fatal(e)
			}
			all = append(all, t)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			b.Fatal(e)
		}
	} else {
		rows, e := st.DB().Query(`SELECT name,sql FROM sqlite_master WHERE type='trigger' AND name LIKE 'tms_sync_%'`)
		if e != nil {
			b.Fatal(e)
		}
		for rows.Next() {
			var t quietTrigger
			if e = rows.Scan(&t.name, &t.sql); e != nil {
				rows.Close()
				b.Fatal(e)
			}
			all = append(all, t)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			b.Fatal(e)
		}
	}
	return func(enabled bool) {
		for _, t := range all {
			var query string
			if driver == "postgres" {
				action := "DISABLE"
				if enabled {
					action = "ENABLE"
				}
				query = `ALTER TABLE "` + t.table + `" ` + action + ` TRIGGER "` + t.name + `"`
			} else {
				if _, e := st.DB().Exec(`DROP TRIGGER IF EXISTS "` + t.name + `"`); e != nil {
					b.Fatal(e)
				}
				if !enabled {
					continue
				}
				query = t.sql
			}
			if _, e := st.DB().Exec(query); e != nil {
				b.Fatal(e)
			}
		}
	}
}

func BenchmarkSyncStateVersionWrite(b *testing.B) {
	for _, driver := range []string{"sqlite", "postgres"} {
		b.Run(driver, func(b *testing.B) {
			ctx, h, u, dev, id, state := quietCalendarFixture(b, driver, 1000)
			toggle := syncVersionBenchmarkTriggers(b, h.store, driver)
			var values []string
			for n := 0; n < 2; n++ {
				state.Key = fmt.Sprintf("sync-write-version-key-%032d", n)
				state.Response = "<Replay><Key>" + state.Key + "</Key>" + strings.Repeat("exact replay ", 400) + "</Replay>"
				raw, e := json.Marshal(state)
				if e != nil {
					b.Fatal(e)
				}
				values = append(values, string(raw))
			}
			for _, mode := range []string{"previous", "version"} {
				b.Run(mode, func(b *testing.B) {
					toggle(mode == "version")
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						if e := h.store.PutFlowSyncState(ctx, u.ID, dev.ID, id, values[i%2]); e != nil {
							b.Fatal(e)
						}
					}
					b.StopTimer()
				})
			}
		})
	}
}
