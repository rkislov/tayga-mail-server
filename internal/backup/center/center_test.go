package center

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) (*Center, string) {
	t.Helper()
	ctx := t.Context()
	cfg := config.Default()
	cfg.Storage = config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "main.db")}}
	cfg.Mailstore.Root = t.TempDir()
	cfg.Reliability = config.ReliabilityConfig{BackupDir: t.TempDir(), KeepLast: 1}
	st, err := storage.Open(ctx, cfg.Storage)
	check(t, err)
	t.Cleanup(func() { st.Close() })
	tenant, err := st.CreateTenant(ctx, "example")
	check(t, err)
	domain, err := st.CreateDomain(ctx, tenant.ID, "example.test")
	check(t, err)
	u, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "t@example.test", LocalPart: "t", PasswordHash: "unused", AuthSource: "local", Enabled: true})
	check(t, err)
	ms := mailstore.New(cfg.Mailstore.Root)
	root, err := ms.EnsureUser(u.Email)
	check(t, err)
	mb, err := st.EnsureMailbox(ctx, u.ID, "INBOX", root)
	check(t, err)
	rel, size, err := ms.Deliver(u.Email, "INBOX", []byte("Subject: Synthetic\r\n\r\nhello"))
	check(t, err)
	_, err = st.InsertMessage(ctx, &storage.Message{MailboxID: mb.ID, FilePath: rel, Size: size, InternalDate: time.Now().UTC()})
	check(t, err)
	c := New(ctx, cfg, st.(*storage.Store), slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	t.Cleanup(func() { c.busy.Lock(); c.busy.Unlock() })
	return c, filepath.Join(cfg.Mailstore.Root, rel)
}

func finished(t *testing.T, c *Center) Status {
	t.Helper()
	c.busy.Lock()
	defer c.busy.Unlock()
	state, err := c.Status(t.Context())
	check(t, err)
	if state.Running || len(state.History) == 0 {
		t.Fatal(state)
	}
	return state
}

func TestCreateVerifyAndDetectTampering(t *testing.T) {
	c, file := fixture(t)
	ctx := t.Context()
	check(t, c.Create(ctx, "local"))
	j := finished(t, c).History[0]
	if j.State != "ok" || !j.CanVerify || !j.Verified || j.Bytes <= 0 {
		t.Fatal(j)
	}
	// Verification must not consult or replace live messages.
	check(t, os.Remove(file))
	check(t, c.Verify(ctx, j.ID))
	v := finished(t, c).History[0]
	if !v.Verified || v.SourceID != j.ID || v.CanVerify {
		t.Fatal(v)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("restore touched live mail")
	}
	dir, err := c.targets[0].directory(false)
	check(t, err)
	check(t, os.WriteFile(filepath.Join(dir, j.ID, c.dbFile()), []byte("not a database"), 0600))
	check(t, c.Verify(ctx, j.ID))
	if v := finished(t, c).History[0]; v.Error != "verification" || v.Verified {
		t.Fatal(v)
	}
	check(t, c.Create(ctx, "local"))
	if j := finished(t, c).History[0]; j.Error != "snapshot" || j.CanVerify {
		t.Fatal(j)
	}
}

func TestScheduleAdvancesAndOnlyRotatesAfterSuccess(t *testing.T) {
	c, file := fixture(t)
	ctx := t.Context()
	check(t, c.Create(ctx, "local"))
	first := finished(t, c).History[0]
	dir, err := c.targets[0].directory(false)
	check(t, err)
	unknown := filepath.Join(dir, "external-backup")
	check(t, os.WriteFile(unknown, []byte("foreign"), 0600))
	s := Schedule{Enabled: true, Target: "local", Frequency: "daily", Time: "09:30", Timezone: "Europe/Moscow", Rotate: true, KeepLast: 1}
	check(t, c.SetSchedule(ctx, s))
	l, err := c.load(ctx)
	check(t, err)
	if l.NextRun == nil || l.NextRun.Hour() != 6 {
		t.Fatal(l.NextRun)
	}
	check(t, os.Rename(file, file+".moved"))
	check(t, c.start(ctx, *l.NextRun, "", ""))
	result := finished(t, c)
	if result.History[0].State != "failed" || len(result.History) != 2 || !result.NextRun.After(*l.NextRun) {
		t.Fatal(result)
	}
	_, err = os.Stat(filepath.Join(dir, first.ID))
	check(t, err)
	check(t, os.Rename(file+".moved", file))
	check(t, c.start(ctx, *result.NextRun, "", ""))
	after := finished(t, c)
	if len(after.History) != 4 || after.History[0].Kind != "rotate" || after.History[0].Removed != 1 || after.History[3].CanVerify || !after.History[1].CanVerify {
		t.Fatal(after)
	}
	if _, err := os.Stat(filepath.Join(dir, first.ID)); !os.IsNotExist(err) {
		t.Fatal("expired copy still exists")
	}
	_, err = os.Stat(unknown)
	check(t, err)
	if err := c.Verify(ctx, first.ID); err != ErrInvalid {
		t.Fatal("verified expired copy")
	}
	check(t, c.start(ctx, *result.NextRun, "", ""))
	if len(finished(t, c).History) != 4 {
		t.Fatal("replayed same slot")
	}
}

func TestRecoveryPolicyAndBoundaries(t *testing.T) {
	c, _ := fixture(t)
	ctx := t.Context()
	c.busy.Lock()
	err := c.Create(ctx, "local")
	c.busy.Unlock()
	if err != ErrBusy {
		t.Fatal(err)
	}
	l, err := c.load(ctx)
	check(t, err)
	l.add(Job{ID: storage.NewID(), Target: "local", Kind: "create", State: "running"})
	check(t, c.save(ctx, l))
	check(t, c.start(ctx, time.Now(), "", ""))
	if j := finished(t, c).History[0]; j.State != "interrupted" || j.CanVerify {
		t.Fatal(j)
	}
	if err := c.Create(ctx, "../../etc"); err != ErrInvalid {
		t.Fatal(err)
	}
	if err := c.Verify(ctx, "../"); err != ErrInvalid {
		t.Fatal(err)
	}
	c.policy.MinFreeBytes = ^uint64(0)
	check(t, c.Create(ctx, "local"))
	if j := finished(t, c).History[0]; j.Error != "space" {
		t.Fatal(j)
	}
	mount := Target{ID: "nas", Kind: "mounted", path: t.TempDir()}
	if _, err := mount.directory(true); err == nil {
		t.Fatal("unmounted disk accepted")
	}
	check(t, os.WriteFile(filepath.Join(mount.path, ".tayga-target-nas"), nil, 0600))
	if _, err := mount.directory(true); err != nil {
		t.Fatal(err)
	}
	mount.path = t.TempDir()
	check(t, os.Symlink(t.TempDir(), filepath.Join(mount.path, "tayga-center")))
	mount.Kind = "local"
	if _, err := mount.directory(true); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestScheduleWallClockAndBounds(t *testing.T) {
	min := Retention{3, 14}
	s := Schedule{Enabled: true, Frequency: "weekly", Weekday: 0, Time: "02:30", Timezone: "Europe/Berlin", KeepLast: 3, KeepDays: 14}
	// 02:30 is skipped on March 29, 2026.
	at, err := s.next(time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC), min)
	check(t, err)
	if !at.Equal(time.Date(2026, 4, 5, 0, 30, 0, 0, time.UTC)) {
		t.Fatal(at)
	}
	s.Frequency = "daily"
	at, err = s.next(time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC), min)
	check(t, err)
	next, err := s.next(*at, min)
	check(t, err)
	if at.Day() != 25 || next.Day() != 26 {
		t.Fatal(at, next)
	}
	for _, bad := range []func(*Schedule){
		func(s *Schedule) { s.Time = "24:00" }, func(s *Schedule) { s.Weekday = 7 }, func(s *Schedule) { s.Frequency = "hourly" },
		func(s *Schedule) { s.Timezone = "Not/AZone" }, func(s *Schedule) { s.KeepDays = 13 }, func(s *Schedule) { s.KeepLast = 2 },
	} {
		v := s
		bad(&v)
		if _, err := v.next(time.Now(), min); err != ErrInvalid {
			t.Fatal(v, err)
		}
	}
}

func TestHistoryLimitVerificationAndShutdown(t *testing.T) {
	c, _ := fixture(t)
	ctx := t.Context()
	check(t, c.Create(ctx, "local"))
	first := finished(t, c).History[0]
	l, err := c.load(ctx)
	check(t, err)
	for i := 1; i < historyLimit; i++ {
		l.add(Job{ID: storage.NewID(), State: "ok", Kind: "verify"})
	}
	check(t, c.save(ctx, l))
	check(t, c.Verify(ctx, first.ID))
	result := finished(t, c)
	if len(result.History) != historyLimit || !result.History[0].Verified {
		t.Fatal(result.History[0])
	}
	var cancel context.CancelFunc
	c.ctx, cancel = context.WithCancel(ctx)
	cancel()
	notified := false
	c.notify = func(ctx context.Context, target, kind, code string) {
		notified = ctx.Err() == nil && code == "interrupted"
	}
	l.add(Job{ID: storage.NewID(), State: "running", Kind: "create", Error: "snapshot"})
	if !c.finish(l) || !notified {
		t.Fatal("missed interrupted job")
	}
}

func TestMountScheduleAndRemoval(t *testing.T) {
	c, _ := fixture(t)
	ctx := t.Context()
	dest := Target{ID: "nas", Name: "NAS", Kind: "mounted", path: t.TempDir()}
	marker := filepath.Join(dest.path, ".tayga-target-nas")
	check(t, os.WriteFile(marker, nil, 0600))
	c.targets = append(c.targets, dest)
	check(t, c.Create(ctx, dest.ID))
	j := finished(t, c).History[0]
	if j.State != "ok" || j.Target != "nas" {
		t.Fatal(j)
	}
	check(t, os.Remove(marker))
	check(t, c.Verify(ctx, j.ID))
	if v := finished(t, c).History[0]; v.Error != "storage" {
		t.Fatal(v)
	}
	check(t, os.WriteFile(marker, nil, 0600))
	check(t, c.Verify(ctx, j.ID))
	if v := finished(t, c).History[0]; !v.Verified {
		t.Fatal(v)
	}
}

func TestUnavailableCenter(t *testing.T) {
	c, _ := fixture(t)
	ctx := t.Context()
	cfg := config.Default()
	cfg.Storage.Driver = "sqlite"
	for _, reason := range []string{"not_configured", "unsupported_storage", "unsupported_topology"} {
		switch reason {
		case "unsupported_storage":
			cfg.Reliability = c.policy
			cfg.Mailstore.ObjectStore.Enabled = true
		case "unsupported_topology":
			cfg.Mailstore.ObjectStore.Enabled = false
			cfg.HA.Mode = "sticky"
		}
		m := New(ctx, cfg, c.store, c.log, nil)
		s, err := m.Status(ctx)
		check(t, err)
		if s.Available || s.Reason != reason {
			t.Fatal(s)
		}
		if err := m.Create(ctx, "local"); err != ErrUnavailable {
			t.Fatal(err)
		}
	}
}
