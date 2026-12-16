package reliability

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tayga/tms/internal/backup/rotation"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/ha"
	"github.com/tayga/tms/internal/notify"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T, db string) (*Monitor, *config.Config, map[string]string) {
	t.Helper()
	cfg := config.Default()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	cfg.Storage.SQLite.Path = filepath.Join(root, "test.db")
	cfg.Log.File = filepath.Join(root, "log.txt")
	cfg.Mailstore.Root = root
	cfg.HTTP.Admins = []string{" YAML@EXAMPLE.TEST "}
	cfg.Reliability.MinFreePercent = 0
	cfg.Reliability.MinFreeBytes = 0
	ctx := t.Context()
	var driver storage.Driver
	if db == "postgres" {
		driver, _ = postgresfixture.Open(t)
		cfg.Storage.Driver = "postgres"
	} else {
		driver, err = storage.Open(ctx, cfg.Storage)
		must(t, err)
		t.Cleanup(func() { driver.Close() })
	}
	st := driver.(*storage.Store)
	org, err := st.CreateTenant(ctx, "health")
	must(t, err)
	dom, err := st.CreateDomain(ctx, org.ID, "example.test")
	must(t, err)
	users := map[string]string{}
	for name, role := range map[string]string{"root": "admin", "yaml": "user", "tenant": "tenant_admin", "domain": "domain_admin", "private": "user", "disabled": "global_admin"} {
		u, err := st.CreateUser(ctx, &storage.User{TenantID: org.ID, DomainID: dom.ID, Email: name + "@example.test", LocalPart: name, Roles: role, Enabled: name != "disabled"})
		must(t, err)
		users[name] = u.ID
	}
	hub := notify.NewHub()
	hub.SetSink(func(string, notify.Event) error { t.Error("event enqueued twice"); return nil })
	m := New(cfg, st, hub, func() []string { return cfg.HTTP.Admins }, ha.AlwaysLeader{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return m, cfg, users
}

func TestReliabilityFlowSync(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			m, cfg, users := fixture(t, driver)
			ctx := t.Context()
			var count int
			// The fake endpoint is only used to assert the local outbox. No sender runs.
			_, err := m.store.DB().ExecContext(ctx, `INSERT INTO webpush_subscriptions(endpoint,user_id,subscription)
			SELECT 'https://push.invalid/' || id,id,'{}' FROM users`)
			must(t, err)
			history := func(want int) {
				t.Helper()
				for name, id := range users {
					n := 0
					if name == "root" || name == "yaml" {
						n = want
					}
					rows, err := m.store.ListUserNotifications(ctx, id, -1, 50)
					must(t, err)
					if len(rows) != n {
						t.Fatalf("history for %s: %d want %d", name, len(rows), n)
					}
					for _, row := range rows {
						if strings.Contains(row.Payload, "private@") || strings.Contains(row.Payload, users["private"]) || !strings.Contains(row.Payload, `"href":"admin"`) {
							t.Fatalf("bad journal payload: %s", row.Payload)
						}
					}
				}
				must(t, m.store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM webpush_jobs`).Scan(&count))
				if count != 2*want {
					t.Fatalf("unexpected push job count %d want %d", count, 2*want)
				}
			}
			start := time.Now().UTC().Add(-time.Hour)
			n := 0
			record := func(folder string, failed bool) {
				t.Helper()
				n++
				result := storage.FlowSyncResult{Key: folder, Protocol: "ews", Client: "Outlook", Command: "SyncFolderItems", Folder: folder, Failed: failed}
				must(t, m.store.WriteFlowDiagnostics(ctx, []storage.FlowDiagnostic{{UserID: users["private"], RequestID: fmt.Sprint(n), At: start.Add(time.Duration(n) * time.Minute), Details: "{}", Sync: []storage.FlowSyncResult{result}}}, start))
			}
			record("archive", true)
			record("archive", true)
			m.check(ctx)
			history(0)
			record("archive", true)
			m.check(ctx)
			history(1)
			s := m.Snapshot()
			if !s.SyncAvailable || s.SyncTotal != 1 || s.Sync[0].Failures != 3 || s.Sync[0].Email != "private@example.test" || s.Sync[0].UserID != users["private"] {
				t.Fatalf("snapshot: %+v", s)
			}
			if len(m.hub.Recent(users["root"], 10)) != 1 || len(m.hub.Recent(users["domain"], 10)) != 0 {
				t.Fatal("live recipient mismatch")
			}
			// Construct a new worker with the same database, no process-local state.
			m = New(cfg, m.store, notify.NewHub(), m.admins, ha.AlwaysLeader{}, m.log)
			m.HistoryReady = func() bool { return false }
			m.check(ctx)
			if m.Snapshot().SyncAvailable {
				t.Fatal("unavailable diagnostics presented as healthy")
			}
			history(1)
			m.HistoryReady = nil
			record("archive", true)
			record("inbox", false)
			m.check(ctx)
			history(1)
			for range 3 {
				record("inbox", true)
			}
			m.check(ctx)
			history(1)
			if m.Snapshot().Sync[0].Failures != 7 {
				t.Fatal("same mailbox/protocol should be grouped")
			}
			record("archive", false)
			m.check(ctx)
			history(1)
			record("inbox", false)
			m.check(ctx)
			m.check(ctx)
			history(2)
			if m.Snapshot().SyncTotal != 0 || s.Sync[0].Failures != 3 {
				t.Fatal("recovery or previous snapshot corrupted")
			}
			if !strings.Contains(m.hub.Recent(users["root"], 1)[0].Title, "восстановлена") {
				t.Fatal("missing recovery")
			}
			for range 3 {
				record("inbox", true)
			}
			m.check(ctx)
			history(3)
		})
	}
}

func TestReliabilityDisks(t *testing.T) {
	m, cfg, users := fixture(t, "sqlite")
	ctx := t.Context()
	m.cfg.MinFreePercent = 100
	m.check(ctx)
	m.check(ctx)
	s := m.Snapshot()
	if len(s.Disks) != 3 || s.Disks[0].State != "low" || s.Disks[0].Available == 0 || len(m.hub.Recent(users["root"], 20)) != 1 {
		t.Fatalf("disk warning: %+v", s)
	}
	m.cfg.MinFreePercent = 0
	m.check(ctx)
	if m.Snapshot().Disks[0].State != "ok" || len(m.hub.Recent(users["root"], 20)) != 2 {
		t.Fatal("disk recovery")
	}
	cfg.Storage.Driver = "postgres"
	if len(volumes(cfg)) != 2 {
		t.Fatal("remote database volume inferred")
	}
	cfg.Reliability.BackupDir = filepath.Join(cfg.Mailstore.Root, "missing")
	cfg.Reliability.DatabaseDir = cfg.Mailstore.Root
	m.volumes = volumes(cfg)
	m.check(ctx)
	if d := m.Snapshot().Disks; len(d) != 4 || d[3].State != "unavailable" {
		t.Fatalf("missing backup volume: %+v", d)
	}
	cfg.Reliability.MinFreePercent = 100
	if required(math.MaxUint64, cfg.Reliability) != math.MaxUint64 {
		t.Fatal("threshold overflow")
	}
	cfg.Reliability.MinFreePercent = 10
	if required(101, cfg.Reliability) != 11 {
		t.Fatal("threshold rounding")
	}
}

type standby struct{}

func (standby) IsLeader() bool { return false }

func TestReliabilityScheduledRotation(t *testing.T) {
	m, cfg, users := fixture(t, "sqlite")
	ctx := t.Context()
	dir := filepath.Join(cfg.Mailstore.Root, "copies")
	must(t, os.Mkdir(dir, 0700))
	for _, name := range []string{"first", "second", "other"} {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte(name), 0600))
		if name != "other" {
			must(t, rotation.Register(ctx, dir, name, "manual"))
		}
	}
	cfg.Reliability.BackupDir = dir
	cfg.Reliability.KeepLast = 1
	cfg.Reliability.KeepDays = 0
	cfg.Reliability.RotateBackups = true
	m = New(cfg, m.store, m.hub, m.admins, standby{}, m.log)
	m.rotate(ctx)
	if _, err := os.Stat(filepath.Join(dir, "first")); err != nil {
		t.Fatal("standby pruned")
	}
	m.leader = ha.AlwaysLeader{}
	m.rotate(ctx)
	m.check(ctx)
	r := m.Snapshot().Rotation
	if r.State != "ok" || r.Managed != 2 || r.Removed != 1 || r.Bytes != 5 || r.LastRun == nil {
		t.Fatalf("rotation: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "first")); !os.IsNotExist(err) {
		t.Fatal("old copy retained")
	}
	if _, err := os.Stat(filepath.Join(dir, "other")); err != nil {
		t.Fatal("unmanaged copy removed")
	}
	must(t, os.WriteFile(filepath.Join(dir, "second"), []byte("corrupt"), 0600))
	m.rotate(ctx)
	m.check(ctx)
	m.check(ctx)
	if m.Snapshot().Rotation.State != "failed" || len(m.hub.Recent(users["root"], 20)) != 1 {
		t.Fatal("failed run needs one warning")
	}
}

func TestReliabilityConcurrentWorkers(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			m, _, users := fixture(t, driver)
			var wg sync.WaitGroup
			for range 5 {
				wg.Go(func() { m.alert(context.Background(), time.Now(), "flowsync", "one", "Test", "", "") })
			}
			wg.Wait()
			rows, err := m.store.ListUserNotifications(t.Context(), users["root"], -1, 12)
			must(t, err)
			if len(rows) != 1 {
				t.Fatalf("journal length %d", len(rows))
			}
		})
	}
}
