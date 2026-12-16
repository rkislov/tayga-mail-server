package storage

import (
	"context"
	"database/sql"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage/migrations"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestUpgradeFrom1311PreservesExistingSettings(t *testing.T) {
	cfg := config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "release.db")}}
	exercise1311Upgrade(t, cfg, DialectSQLite, cfg.SQLite.Path)
}
func TestPostgresUpgradeFrom1311PreservesExistingSettings(t *testing.T) {
	raw := os.Getenv("TAYGA_TEST_CLUSTER_POSTGRES_DSN")
	if raw == "" {
		t.Skip("set PostgreSQL integration DSN")
	}
	ctx := context.Background()
	admin, err := sql.Open("postgres", raw)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "release_upgrade_" + strings.ReplaceAll(NewID(), "-", "")
	if _, err = admin.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer admin.ExecContext(ctx, `DROP SCHEMA `+schema+` CASCADE`)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	cfg := config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: u.String()}}
	exercise1311Upgrade(t, cfg, DialectPostgres, u.String())
}
func exercise1311Upgrade(t *testing.T, cfg config.StorageConfig, dialect Dialect, dsn string) {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open(cfg.Driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `CREATE TABLE schema_migrations(version TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	entries, err := fs.Glob(migrations.FS, "*."+cfg.Driver+".sql")
	if err != nil {
		t.Fatal(err)
	}
	archived, err := fs.Glob(migrations.FS, "legacy/*."+cfg.Driver+".sql")
	if err != nil {
		t.Fatal(err)
	}
	entries = append(entries, archived...)
	sort.Slice(entries, func(i, j int) bool { return filepath.Base(entries[i]) < filepath.Base(entries[j]) })
	for _, name := range entries {
		if filepath.Base(name)[:3] > "088" {
			continue
		}
		if err = applyMigration(ctx, db, dialect, name); err != nil {
			t.Fatal(err)
		}
	}
	var before int
	if err = db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&before); err != nil || before != 88 {
		t.Fatalf("baseline: %d %v", before, err)
	}
	if _, err = db.Exec(`INSERT INTO settings(key,value) VALUES('release.upgrade.fixture','retained')`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO xmpp_pep_nodes(id,owner_bare_jid,node) VALUES ('n','owner@example.test','archived')`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO xmpp_pep_items(id,node_id,item_id,payload) VALUES ('k','n','current','fixture-public-key')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if st, e := OpenExisting(ctx, cfg); e == nil {
		st.Close()
		t.Fatal("serving process upgraded historical schema")
	}
	st, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got, ok, e := st.GetSetting(ctx, "release.upgrade.fixture"); e != nil || !ok || got != "retained" {
		t.Fatalf("lost setting: %s %v", got, e)
	}
	var key string
	if err = st.DB().QueryRow(`SELECT payload FROM xmpp_pep_items WHERE id='k'`).Scan(&key); err != nil || key != "fixture-public-key" {
		t.Fatalf("lost archived key: %s %v", key, err)
	}
	var count int
	if err = st.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil || count != len(entries) {
		t.Fatalf("upgraded: got %d migrations, want %d, error %v", count, len(entries), err)
	}
	rows, err := st.DB().Query(`SELECT version FROM schema_migrations WHERE version LIKE '089%' OR version LIKE '098%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		if err = rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(v, "."+cfg.Driver) {
			t.Fatal(v)
		}
	}
}
