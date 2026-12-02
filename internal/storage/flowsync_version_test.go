package storage

import (
	"github.com/tayga/tms/internal/storage/migrations"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
)

func TestSyncStateVersionsCoverPayloadBlobsAndActivity(t *testing.T) {
	configs := []config.StorageConfig{{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "versions.db")}}}
	if pg := bookingPostgresConfig(t); pg != nil {
		configs = append(configs, *pg)
	}
	for _, cfg := range configs {
		t.Run(cfg.Driver, func(t *testing.T) {
			st, alice, bob := syncCompactFixture(t, cfg)
			ctx := t.Context()
			raw := syncFixtureJSON("long-client-key-version-one")
			read := func(user, client string) string {
				t.Helper()
				v, e := st.FlowSyncStateVersion(ctx, user, client, "inbox")
				if e != nil || v == "" {
					t.Fatal("missing version", e)
				}
				return v
			}
			for _, c := range []string{"eas:one", "eas:two"} {
				if e := st.PutFlowSyncState(ctx, alice.ID, c, "inbox", raw); e != nil {
					t.Fatal(e)
				}
			}
			if e := st.PutFlowSyncState(ctx, bob.ID, "eas:one", "inbox", raw); e != nil {
				t.Fatal(e)
			}
			first, second, other := read(alice.ID, "eas:one"), read(alice.ID, "eas:two"), read(bob.ID, "eas:one")
			body, v, e := st.FlowSyncStateWithVersion(ctx, alice.ID, "eas:one", "inbox")
			if e != nil || body != raw || v != first {
				t.Fatal("atomic read changed payload", e)
			}
			if v, e = st.FlowSyncStateVersion(ctx, alice.ID, "missing", "inbox"); e != nil || v != "" {
				t.Fatal("missing row version", v, e)
			}
			if e = st.PutFlowSyncState(ctx, alice.ID, "eas:one", "inbox", raw); e != nil {
				t.Fatal(e)
			}
			if read(alice.ID, "eas:one") != first {
				t.Fatal("identical state changed version")
			}
			if _, e = st.db.ExecContext(ctx, st.rebind(`UPDATE flowsync_states SET updated_at=?,seen_at=? WHERE user_id=? AND client_id=?`), time.Now().UTC(), time.Now().UTC(), alice.ID, "eas:one"); e != nil {
				t.Fatal(e)
			}
			if read(alice.ID, "eas:one") != first {
				t.Fatal("activity invalidated payload")
			}
			changed := strings.Replace(raw, "long-client-key-version-one", "long-client-key-version-two", -1)
			if e = st.PutFlowSyncState(ctx, alice.ID, "eas:one", "inbox", changed); e != nil {
				t.Fatal(e)
			}
			if read(alice.ID, "eas:one") == first || read(alice.ID, "eas:two") != second {
				t.Fatal("replay/key change not scoped")
			}
			if body, _, e = st.FlowSyncStateWithVersion(ctx, alice.ID, "eas:one", "inbox"); e != nil || body != changed {
				t.Fatal("replay bytes changed", e)
			}
			// Shared Items blobs are referenced by both clients. Mutation/repair must
			// invalidate both, while preserving isolation from the other user.
			var id string
			var data []byte
			if e = st.db.QueryRowContext(ctx, st.rebind(`SELECT b.id,b.data FROM flowsync_states s JOIN flowsync_state_blobs b ON b.id=s.snapshot_id WHERE s.user_id=? AND s.client_id=? AND s.collection_id='inbox'`), alice.ID, "eas:one").Scan(&id, &data); e != nil {
				t.Fatal(e)
			}
			before1, before2 := read(alice.ID, "eas:one"), read(alice.ID, "eas:two")
			if _, e = st.db.ExecContext(ctx, st.rebind(`UPDATE flowsync_state_blobs SET data=? WHERE id=?`), []byte("corrupt gzip"), id); e != nil {
				t.Fatal(e)
			}
			if read(alice.ID, "eas:one") == before1 || read(alice.ID, "eas:two") == before2 || read(bob.ID, "eas:one") != other {
				t.Fatal("blob mutation missed/scoped incorrectly")
			}
			if _, _, e = st.FlowSyncStateWithVersion(ctx, alice.ID, "eas:one", "inbox"); e == nil {
				t.Fatal("corruption bypassed validation")
			}
			if _, e = st.db.ExecContext(ctx, st.rebind(`UPDATE flowsync_state_blobs SET data=? WHERE id=?`), data, id); e != nil {
				t.Fatal(e)
			}
			if read(alice.ID, "eas:one") == before1 {
				t.Fatal("blob repair reused old version")
			}
			if body, _, e = st.FlowSyncStateWithVersion(ctx, alice.ID, "eas:one", "inbox"); e != nil || body != changed {
				t.Fatal("repair changed replay", e)
			}
			// Delete/recreate with the same logical bytes cannot reuse row identity.
			before1 = read(alice.ID, "eas:one")
			if _, e = st.db.ExecContext(ctx, st.rebind(`DELETE FROM flowsync_states WHERE user_id=? AND client_id=? AND collection_id='inbox'`), alice.ID, "eas:one"); e != nil {
				t.Fatal(e)
			}
			if e = st.PutFlowSyncState(ctx, alice.ID, "eas:one", "inbox", changed); e != nil {
				t.Fatal(e)
			}
			if read(alice.ID, "eas:one") == before1 {
				t.Fatal("state ABA reused identity")
			}
			before1 = read(alice.ID, "eas:one")
			tx, e := st.db.BeginTx(ctx, nil)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = tx.ExecContext(ctx, st.rebind(`UPDATE flowsync_states SET state=? WHERE user_id=? AND client_id=? AND collection_id='inbox'`), "rollback", alice.ID, "eas:one"); e != nil {
				tx.Rollback()
				t.Fatal(e)
			}
			if st.dialect == DialectPostgres {
				if got := read(alice.ID, "eas:one"); got != before1 {
					tx.Rollback()
					t.Fatal("uncommitted version visible")
				}
			}
			if e = tx.Rollback(); e != nil {
				t.Fatal(e)
			}
			if read(alice.ID, "eas:one") != before1 {
				t.Fatal("rollback changed version")
			}
			// Foreign scope metadata is a real state change; ordinary validation remains.
			var foreign string
			if e = st.db.QueryRowContext(ctx, st.rebind(`SELECT snapshot_id FROM flowsync_states WHERE user_id=? AND client_id='eas:one'`), bob.ID).Scan(&foreign); e != nil {
				t.Fatal(e)
			}
			if _, e = st.db.ExecContext(ctx, st.rebind(`UPDATE flowsync_states SET snapshot_id=? WHERE user_id=? AND client_id='eas:one'`), foreign, alice.ID); e != nil {
				t.Fatal(e)
			}
			if read(alice.ID, "eas:one") == before1 {
				t.Fatal("foreign reference reused version")
			}
			if _, _, e = st.FlowSyncStateWithVersion(ctx, alice.ID, "eas:one", "inbox"); e == nil {
				t.Fatal("foreign scope disclosed")
			}
		})
	}
}

func TestSyncStateVersionLegacyCompactionAndTouch(t *testing.T) {
	st, alice, _ := syncCompactFixture(t, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "legacy-version.db")}})
	ctx := t.Context()
	raw := syncFixtureJSON("legacy-key-version-test")
	old := time.Now().UTC().Add(-40 * 24 * time.Hour)
	if _, e := st.db.ExecContext(ctx, `INSERT INTO flowsync_states(user_id,client_id,collection_id,state,updated_at,seen_at) VALUES(?,?,?,?,?,?)`, alice.ID, "ews:legacy", "inbox", raw, old, old); e != nil {
		t.Fatal(e)
	}
	before, e := st.FlowSyncStateVersion(ctx, alice.ID, "ews:legacy", "inbox")
	if e != nil || before == "" {
		t.Fatal(e)
	}
	if _, e = st.CompactSyncStates(ctx, nil); e != nil {
		t.Fatal(e)
	}
	after, e := st.FlowSyncStateVersion(ctx, alice.ID, "ews:legacy", "inbox")
	if e != nil || after == before {
		t.Fatal("compaction did not version representation", e)
	}
	var seen time.Time
	if e = st.db.QueryRowContext(ctx, `SELECT seen_at FROM flowsync_states WHERE client_id='ews:legacy'`).Scan(&seen); e != nil || !seen.Equal(old) {
		t.Fatal("metadata read refreshed age", e)
	}
	body, v, e := st.FlowSyncStateWithVersion(ctx, alice.ID, "ews:legacy", "inbox")
	if e != nil || body != raw || v != after {
		t.Fatal("lossless atomic read failed", e)
	}
	if e = st.db.QueryRowContext(ctx, `SELECT seen_at FROM flowsync_states WHERE client_id='ews:legacy'`).Scan(&seen); e != nil || seen.Before(time.Now().UTC().Add(-time.Hour)) {
		t.Fatal("validated EWS read lost activity", e)
	}
	again, e := st.FlowSyncStateVersion(ctx, alice.ID, "ews:legacy", "inbox")
	if e != nil || again != after {
		t.Fatal("touch changed logical identity", e)
	}
}

func TestSyncStateVersionAtomicReadDuringWrites(t *testing.T) {
	configs := []config.StorageConfig{{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "atomic.db")}}}
	if pg := bookingPostgresConfig(t); pg != nil {
		configs = append(configs, *pg)
	}
	for _, cfg := range configs {
		t.Run(cfg.Driver, func(t *testing.T) {
			st, user, _ := syncCompactFixture(t, cfg)
			ctx := t.Context()
			if e := st.PutFlowSyncState(ctx, user.ID, "atomic", "scope", "even"); e != nil {
				t.Fatal(e)
			}
			done := make(chan error, 1)
			go func() {
				for i := 1; i <= 100; i++ {
					raw := "even"
					if i%2 != 0 {
						raw = "odd"
					}
					if _, e := st.db.ExecContext(ctx, st.rebind(`UPDATE flowsync_states SET state=? WHERE user_id=? AND client_id='atomic' AND collection_id='scope'`), raw, user.ID); e != nil {
						done <- e
						return
					}
				}
				done <- nil
			}()
			for i := 0; i < 100; i++ {
				raw, version, e := st.FlowSyncStateWithVersion(ctx, user.ID, "atomic", "scope")
				if e != nil {
					t.Fatal(e)
				}
				_, suffix, _ := strings.Cut(version, ":")
				n, e := strconv.ParseInt(suffix, 10, 64)
				if e != nil {
					t.Fatal(e)
				}
				want := "even"
				if n%2 != 0 {
					want = "odd"
				}
				if raw != want {
					t.Fatalf("version/payload skew: %s %s", version, raw)
				}
			}
			if e := <-done; e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestTransferPreVersionSyncState(t *testing.T) {
	pg := bookingPostgresConfig(t)
	if pg == nil {
		t.Skip("isolated PostgreSQL transfer")
	}
	path := filepath.Join(t.TempDir(), "pre-version.db")
	source, user, _ := syncCompactFixture(t, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: path}})
	ctx := t.Context()
	raw := syncFixtureJSON("old-schema-client-key-unchanged")
	if e := source.PutFlowSyncState(ctx, user.ID, "legacy-device", "inbox", raw); e != nil {
		t.Fatal(e)
	}
	tx, e := source.db.BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"102_chat_reply_count.sqlite", "101_sync_state_version.sqlite"} {
		ddl, e := migrations.FS.ReadFile(name + ".sql")
		if e != nil {
			tx.Rollback()
			t.Fatal(e)
		}
		_, down, ok := strings.Cut(string(ddl), "-- +goose Down")
		if !ok {
			tx.Rollback()
			t.Fatal("missing down script")
		}
		if e = execScript(ctx, tx, down); e != nil {
			tx.Rollback()
			t.Fatal(e)
		}
		if _, e = tx.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=?`, name); e != nil {
			tx.Rollback()
			t.Fatal(e)
		}
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	if e = source.Close(); e != nil {
		t.Fatal(e)
	}
	targetDriver, e := Open(ctx, *pg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { targetDriver.Close() })
	target := targetDriver.(*Store)
	report, e := TransferSQLiteToPostgres(ctx, path, target, nil)
	if e != nil || !report.Verified {
		t.Fatal("legacy transfer failed", e)
	}
	body, version, e := target.FlowSyncStateWithVersion(ctx, user.ID, "legacy-device", "inbox")
	if e != nil || body != raw || version == "" {
		t.Fatal("legacy generation/replay not initialized", e)
	}
}
