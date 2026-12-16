package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/tayga/tms/internal/config"
)

func TestOpenExistingNeverProvisionsMissingSchema(t *testing.T) {
	ctx := context.Background()
	cfg := config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "existing.db")}}
	if st, err := OpenExisting(ctx, cfg); err == nil {
		st.Close()
		t.Fatal("serving process provisioned a missing database")
	}
	db, err := sql.Open("sqlite", cfg.SQLite.Path)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err = db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='schema_migrations'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if count != 0 {
		t.Fatal("OpenExisting created migration metadata")
	}
	st, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	st, err = OpenExisting(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
}

func TestLearningLeaseUpgradePreservesPendingQueue(t *testing.T) {
	ctx := context.Background()
	cfg := config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "upgrade.db")}}
	driver, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	st := driver.(*Store)
	tenant, err := st.CreateTenant(ctx, "upgrade")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := st.CreateDomain(ctx, tenant.ID, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	u, err := st.CreateUser(ctx, &User{TenantID: tenant.ID, DomainID: domain.ID, LocalPart: "owner", Email: "owner@example.com", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := st.EnsureMailbox(ctx, u.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	junk, err := st.EnsureMailbox(ctx, u.ID, "Junk", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.InsertMessage(ctx, &Message{MailboxID: inbox.ID, FilePath: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	st.SetSpamLearningPolicy(func() (bool, string) { return true, "Junk" })
	if _, err = st.MoveMessage(ctx, m.ID, junk.ID); err != nil {
		t.Fatal(err)
	}
	// Reconstruct the pre-upgrade table while keeping a pending correction.
	if _, err = st.DB().Exec(`ALTER TABLE spam_learning_jobs DROP COLUMN lease_token`); err != nil {
		t.Fatal(err)
	}
	if _, err = st.DB().Exec(`DELETE FROM schema_migrations WHERE version='089_spam_learning_lease.sqlite'`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if serving, e := OpenExisting(ctx, cfg); e == nil {
		serving.Close()
		t.Fatal("serving process upgraded the old queue")
	}
	driver, err = Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	st = driver.(*Store)
	jobs, err := st.DueSpamLearning(ctx)
	if err != nil || len(jobs) != 1 || jobs[0].MessageID != m.ID || jobs[0].Class != "spam" {
		t.Fatalf("upgrade lost correction: %+v %v", jobs, err)
	}
	if ok, e := st.ClaimSpamLearning(ctx, &jobs[0]); e != nil || !ok || jobs[0].LeaseToken == "" {
		t.Fatalf("upgraded queue cannot claim: %v %v", ok, e)
	}
	if err = st.FinishSpamLearning(ctx, jobs[0], "spam", ""); err != nil {
		t.Fatal(err)
	}
}

func TestIMAPLeaseUpgradePreservesRunningJobAndCounters(t *testing.T) {
	ctx := context.Background()
	cfg := config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "imap-upgrade.db")}}
	driver, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	st := driver.(*Store)
	defer st.Close()
	tenant, err := st.CreateTenant(ctx, "imap-upgrade")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := st.CreateDomain(ctx, tenant.ID, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	u, err := st.CreateUser(ctx, &User{TenantID: tenant.ID, DomainID: domain.ID, Email: "owner@example.com", LocalPart: "owner", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	box, err := st.EnsureMailbox(ctx, u.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.DB().Exec(`INSERT INTO migration_jobs(id,user_id,kind,status,copied) VALUES('old-import',?,'imap','running',7)`, u.ID); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE migration_imap_receipts`, `ALTER TABLE migration_jobs DROP COLUMN lease_token`, `ALTER TABLE migration_jobs DROP COLUMN lease_until`, `DELETE FROM schema_migrations WHERE version='090_imap_import_lease.sqlite'`} {
		if _, err = st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	if serving, e := OpenExisting(ctx, cfg); e == nil {
		serving.Close()
		t.Fatal("serving process upgraded legacy import schema")
	}
	driver, err = Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	st = driver.(*Store)
	var status, token string
	var copied, until int64
	if err = st.DB().QueryRow(`SELECT status,copied,lease_token,lease_until FROM migration_jobs WHERE id='old-import'`).Scan(&status, &copied, &token, &until); err != nil || status != "running" || copied != 7 || token != "" || until != 0 {
		t.Fatalf("legacy import changed: %s %d %q %d %v", status, copied, token, until, err)
	}
	if _, err = st.DB().Exec(`UPDATE migration_jobs SET lease_token='fresh',lease_until=CAST(strftime('%s','now') AS INTEGER)+60 WHERE id='old-import'`); err != nil {
		t.Fatal(err)
	}
	if err = st.CommitIMAPImport(ctx, &Message{MailboxID: box.ID, FilePath: "fixture"}, "old-import", "fresh", "uid-8"); err != nil {
		t.Fatal(err)
	}
	if err = st.DB().QueryRow(`SELECT copied FROM migration_jobs WHERE id='old-import'`).Scan(&copied); err != nil || copied != 8 {
		t.Fatalf("upgraded counter=%d err=%v", copied, err)
	}
}

func TestFreshSchemaHasOnlyCurrentChat(t *testing.T) {
	ctx := t.Context()
	cfg := config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "new.db")}}
	st, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var retired, channels int
	if err = st.DB().QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND (name LIKE 'xmpp_%' OR name LIKE 'web_chat_%')`).Scan(&retired); err != nil || retired != 0 {
		t.Fatalf("retired tables %d: %v", retired, err)
	}
	if err = st.DB().QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='chat_channels'`).Scan(&channels); err != nil || channels != 1 {
		t.Fatalf("missing channels: %v", err)
	}
	if err = CheckSchema(ctx, st.DB(), DialectSQLite); err != nil {
		t.Fatal(err)
	}
}
