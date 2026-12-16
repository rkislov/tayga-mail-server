package database

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

func TestSQLiteSnapshot(t *testing.T) {
	if !Available("sqlite") || Available("unknown") {
		t.Fatal("invalid backup availability")
	}
	for _, source := range []string{":memory:", filepath.Join(t.TempDir(), "live #1.sqlite")} {
		cfg := config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: source}}
		db, err := storage.Open(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.DB().Exec("INSERT INTO tenants(id,name) VALUES ('first','one')"); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(t.TempDir(), "backup ? #'1")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		cfg.SQLite.Path = filepath.Join(dir, "wrong.sqlite")
		if err := Snapshot(t.Context(), cfg, db.DB(), dir); err != nil {
			t.Fatal(err)
		}
		if _, err := db.DB().Exec("DELETE FROM tenants"); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "main.sqlite")
		before := snapshotBytes(t, path)
		if err := Snapshot(t.Context(), cfg, db.DB(), dir); err == nil {
			t.Fatal("overwrote existing snapshot")
		}
		var verified bool
		err = VerifyWith(t.Context(), "sqlite", dir, "", func(restored *sql.DB) error {
			assertTenant(t, restored)
			if _, err := restored.Exec("DELETE FROM tenants"); err == nil {
				t.Fatal("write to immutable snapshot succeeded")
			}
			verified = true
			return nil
		})
		if err != nil || !verified {
			t.Fatalf("verify: %v", err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 || !bytes.Equal(before, snapshotBytes(t, path)) {
			t.Fatal("verification changed snapshot")
		}
		if err := os.WriteFile(path+"-wal", []byte("unmerged"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := Verify(t.Context(), "sqlite", dir); err == nil {
			t.Fatal("snapshot with sidecar accepted")
		}
		if err := os.Remove(path + "-wal"); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, 64); err != nil {
			t.Fatal(err)
		}
		if err := Verify(t.Context(), "sqlite", dir); err == nil {
			t.Fatal("corrupt snapshot accepted")
		}
	}
}

func snapshotBytes(t *testing.T, path string) []byte {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 || info.Size() == 0 {
		t.Fatalf("snapshot: %v, %v", info, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func assertTenant(t *testing.T, db *sql.DB) {
	t.Helper()
	var name string
	if err := db.QueryRow("SELECT name FROM tenants WHERE id='first'").Scan(&name); err != nil || name != "one" {
		t.Fatalf("missing original tenant: %v", err)
	}
}

func TestFailClosed(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, driver := range []string{"unknown", "sqlite", "postgres"} {
		cfg := config.StorageConfig{Driver: driver}
		if err := Snapshot(ctx, cfg, nil, dir); !errors.Is(err, context.Canceled) {
			t.Errorf("snapshot %s: %v", driver, err)
		}
		if err := Verify(ctx, driver, dir); !errors.Is(err, context.Canceled) {
			t.Errorf("verify %s: %v", driver, err)
		}
		if err := Verify(t.Context(), driver, dir); err == nil {
			t.Fatal("missing snapshot accepted")
		}
		cfg.Postgres.DSN = "postgres://user:secret%xx@example.invalid/db"
		if err := Snapshot(t.Context(), cfg, nil, dir); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("invalid input succeeded or included secret")
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("partial snapshot left behind")
	}
	path := filepath.Join(dir, "main.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE unrelated(n integer)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err := Verify(t.Context(), "sqlite", dir); err == nil {
		t.Fatal("unrelated database accepted")
	}
	link := filepath.Join(t.TempDir(), "main.sqlite")
	if err := os.Symlink(path, link); err != nil {
		t.Skip("symlinks unavailable")
	}
	if err := Verify(t.Context(), "sqlite", filepath.Dir(link)); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatal("symlink accepted")
	}
}

func clearPGEnv(t *testing.T) {
	t.Helper()
	for _, e := range os.Environ() {
		k, v, _ := strings.Cut(e, "=")
		if strings.HasPrefix(k, "PG") {
			t.Setenv(k, v)
			if err := os.Unsetenv(k); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestDumpEnvironment(t *testing.T) {
	clearPGEnv(t)
	for _, dsn := range []string{
		"postgresql://test:p%40ss%20x@db.internal:5440/tayga?sslmode=verify-full&sslrootcert=%2Fca.pem",
		"host=db.internal port=5440 user=test password='p@ss x' dbname=tayga sslmode=verify-full sslrootcert=/ca.pem",
	} {
		env, err := dumpEnv(dsn)
		if err != nil {
			t.Fatal(err)
		}
		for _, required := range []string{"PGDATABASE=tayga", "PGUSER=test", "PGPASSWORD=p@ss x", "PGHOST=db.internal", "PGPORT=5440", "PGSSLMODE=verify-full", "PGSSLROOTCERT=/ca.pem"} {
			if !slices.Contains(env, required) {
				t.Errorf("missing %s", strings.Split(required, "=")[0])
			}
		}
	}
}

func TestPostgresTrialRestore(t *testing.T) {
	if !Available("postgres") {
		t.Skip("requires local PostgreSQL server tools under an unprivileged user")
	}
	clearPGEnv(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	dir := t.TempDir()
	// Use a disposable source too. No test or production DSN is consulted.
	err := withTrialCluster(ctx, "", func(pg trialCluster) error {
		cfg := config.StorageConfig{Driver: "postgres"}
		cfg.Postgres.DSN = "host=" + pg.socket + " port=5432 user=trial_user dbname=trial sslmode=disable"
		st, err := storage.Open(ctx, cfg)
		if err != nil {
			return err
		}
		defer st.Close()
		if _, err := st.DB().ExecContext(ctx, "INSERT INTO tenants(id,name) VALUES ('first','one')"); err != nil {
			return err
		}
		return Snapshot(ctx, cfg, st.DB(), dir)
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "main.dump")
	before := snapshotBytes(t, path)
	if !bytes.HasPrefix(before, []byte("PGDMP")) {
		t.Fatal("not a custom archive")
	}

	// Any environment leak into the verifier would redirect or break it.
	t.Setenv("PGHOSTADDR", "invalid_address")
	t.Setenv("PGSERVICE", "never-load-service")
	t.Setenv("PGPASSWORD", "never-inherit-secret")
	t.Setenv("PGDATA", dir)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	var socket string
	err = VerifyWith(ctx, "postgres", dir, "", func(db *sql.DB) error {
		assertTenant(t, db)
		var local bool
		var super string
		if err := db.QueryRowContext(ctx, "SELECT inet_client_addr() IS NULL,current_setting('is_superuser')").Scan(&local, &super); err != nil {
			return err
		}
		files, err := filepath.Glob(filepath.Join(tmp, ".tayga-restore-*", "data", "postmaster.pid"))
		if err != nil || len(files) != 1 {
			t.Fatal("expected one private Postgres instance")
		}
		pid, err := os.ReadFile(files[0])
		lines := strings.Split(string(pid), "\n")
		if err != nil || len(lines) < 6 || lines[5] != "" {
			t.Fatal("trial server has TCP listeners")
		}
		socket = lines[4]
		if !local || super != "off" || !strings.HasPrefix(socket, "/tmp/tayga-pg-") {
			t.Fatal("restore lacks isolation")
		}
		return nil
	})
	if err != nil || socket == "" {
		t.Fatalf("restore: %v", err)
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) || !bytes.Equal(before, snapshotBytes(t, path)) {
		t.Fatal("verification left socket or changed dump")
	}
	cancelCtx, stop := context.WithCancel(ctx)
	defer stop()
	err = VerifyWith(cancelCtx, "postgres", dir, "", func(db *sql.DB) error {
		stop()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation: %v", err)
	}
	// Exercise cancellation during bootstrap as well. A killed initdb can
	// leave its single-user child writing into the temporary directory.
	bootCtx, cancelBoot := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancelBoot()
	if err := VerifyWith(bootCtx, "postgres", dir, "", func(*sql.DB) error {
		<-bootCtx.Done()
		return bootCtx.Err()
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected bootstrap timeout: %v", err)
	}
	if err := os.Truncate(path, int64(len(before)/2)); err != nil {
		t.Fatal(err)
	}
	if err := Verify(ctx, "postgres", dir); err == nil || !strings.Contains(err.Error(), "pg_restore") {
		t.Fatalf("incomplete archive: %v", err)
	}
	if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
		t.Fatal("temporary restore left behind")
	}
}
