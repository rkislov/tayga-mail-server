// Package database takes consistent online snapshots of Tayga's main database
// and verifies them without opening the configured live database for restore.
// Callers own the private staging directory and publish only verified copies.
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/tayga/tms/internal/config"
	_ "modernc.org/sqlite"
)

// Available reports whether the current user has the tools for both steps.
func Available(driver string) bool {
	switch driver {
	case "sqlite":
		return true
	case "postgres":
		_, err := postgresBin()
		return err == nil
	}
	return false
}

func snapshotPath(driver, dir string) (string, error) {
	var name string
	switch driver {
	case "sqlite":
		name = "main.sqlite"
	case "postgres":
		name = "main.dump"
	default:
		return "", errors.New("unsupported backup database driver")
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return "", errors.New("database backup requires a private staging directory")
	}
	return filepath.Abs(filepath.Join(dir, name))
}

// Snapshot writes main.sqlite from the live SQLite handle or main.dump from
// the PostgreSQL DSN. It never replaces an existing snapshot.
func Snapshot(ctx context.Context, cfg config.StorageConfig, db *sql.DB, dir string) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := snapshotPath(cfg.Driver, dir)
	if err != nil {
		return err
	}
	// VACUUM INTO accepts an existing empty file. Pre-create it exclusively
	// with the same permissions as the pg_dump output.
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	defer func() {
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
	}()
	switch cfg.Driver {
	case "sqlite":
		if err := snapshotSQLite(ctx, db, path); err != nil {
			return fmt.Errorf("snapshot SQLite: %w", err)
		}
	case "postgres":
		if err := dumpPostgres(ctx, cfg.Postgres.DSN, out); err != nil {
			return err
		}
	}
	if info, err := out.Stat(); err != nil || info.Size() == 0 {
		return errors.New("empty database snapshot")
	}
	if err := out.Sync(); err != nil {
		return err
	}
	return ctx.Err()
}

func snapshotSQLite(ctx context.Context, db *sql.DB, path string) error {
	if db == nil {
		return errors.New("SQLite backup requires a live connection")
	}
	// Derive the actual file from the live handle, even if the configuration
	// has since changed. Release Tayga's single connection before the copy.
	var source string
	if err := db.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&source); err != nil {
		return err
	}
	if source != "" {
		// Read the WAL, too. immutable=1 is only correct for the finished copy.
		u := url.URL{Scheme: "file", Path: filepath.ToSlash(source), RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
		reader, err := sql.Open("sqlite", u.String())
		if err != nil {
			return err
		}
		defer reader.Close()
		db = reader
	}
	_, err := db.ExecContext(ctx, "VACUUM main INTO ?", path)
	return err
}

// Verify performs a trial restore and checks the core application schema.
func Verify(ctx context.Context, driver, dir string) error {
	return VerifyWith(ctx, driver, dir, "", nil)
}

// VerifyWith runs check synchronously against the validated, isolated copy.
// The handle is closed on return. Only verify trusted local snapshots, since
// restoring a PostgreSQL archive executes the SQL it contains.
// work is the private parent for the trial PostgreSQL instance (empty uses TMPDIR).
func VerifyWith(ctx context.Context, driver, dir, work string, check func(*sql.DB) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := snapshotPath(driver, dir)
	if err != nil {
		return err
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("missing or invalid database snapshot")
	}
	if driver == "postgres" {
		return verifyPostgres(ctx, path, work, check)
	}
	// A completed VACUUM INTO copy is self-contained. immutable=1 would
	// silently ignore a journal or newer transactions in an adjacent WAL.
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if _, err := os.Lstat(path + suffix); !os.IsNotExist(err) {
			return errors.New("unexpected SQLite snapshot sidecar")
		}
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		return fmt.Errorf("check SQLite snapshot: %w", err)
	}
	if integrity != "ok" {
		return errors.New("SQLite integrity check failed")
	}
	rows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("SQLite foreign key check failed")
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return checkDatabase(ctx, driver, db, check)
}

func checkDatabase(ctx context.Context, driver string, db *sql.DB, check func(*sql.DB) error) error {
	// Accept older backups while requiring a real Tayga database, including
	// migration data and the tables used to locate message files.
	query := "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN "
	if driver == "postgres" {
		query = "SELECT count(*) FROM pg_catalog.pg_tables WHERE schemaname='public' AND tablename IN "
	}
	var tables int
	if err := db.QueryRowContext(ctx, query+"('schema_migrations','domains','users','mailboxes','messages')").Scan(&tables); err != nil {
		return err
	}
	if tables != 5 {
		return errors.New("incomplete Tayga database snapshot")
	}
	var one int
	if err := db.QueryRowContext(ctx, "SELECT 1 FROM schema_migrations WHERE version=$1", "001_init."+driver).Scan(&one); err != nil {
		return fmt.Errorf("check initial Tayga migration: %w", err)
	}
	if check != nil {
		if err := check(db); err != nil {
			return err
		}
	}
	return ctx.Err()
}
