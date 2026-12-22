package storage

import (
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage/migrations"
)

func TestSIPRetryMigrationPreservesWaiting(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	file := "140_sip_retries." + f.s.DialectName() + ".sql"
	raw, err := migrations.FS.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err = execScript(ctx, f.s.db, strings.SplitN(string(raw), "-- +goose Down", 2)[1]); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.db.ExecContext(ctx, f.s.rebind(`DELETE FROM schema_migrations WHERE version=?`), strings.TrimSuffix(file, ".sql")); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, err = f.s.db.ExecContext(ctx, f.s.rebind(`INSERT INTO sip_queue_callbacks(id,tenant_id,extension,number,queued_ms,expires_ms) VALUES(?,?,'710','101',?,?)`), "old", f.user.TenantID, now.UnixMilli(), now.Add(time.Minute).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restored, err := reopened.RestoreSIPQueueCallbacks(ctx, now.UnixMilli())
	if err != nil || len(restored) != 1 || restored[0].ID != "old" || restored[0].Attempts != 0 || restored[0].MaxAttempts != 1 || restored[0].NextMS != 0 {
		t.Fatal("old callback changed", restored, err)
	}
}
