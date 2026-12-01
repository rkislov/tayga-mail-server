package storage_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestOutboundLeasesSQLite(t *testing.T) {
	st, err := storage.Open(context.Background(), config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "lease.db")}})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	peer, err := storage.Open(context.Background(), config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: stPath(st, t)}})
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	testOutboundLeases(t, st, "?", peer)
}
func TestOutboundLeasesPostgres(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	testOutboundLeases(t, st, "$1")
}

func testOutboundLeases(t *testing.T, st storage.Driver, placeholder string, peers ...storage.Driver) {
	ctx := context.Background()
	it, err := st.EnqueueOutbound(ctx, &storage.OutboundItem{EnvelopeFrom: "", EnvelopeTo: "outside@example.net", Data: []byte("mail")})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan []*storage.OutboundItem, 16)
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		claimStore := st
		if len(peers) > 0 && i%2 == 1 {
			claimStore = peers[0]
		}
		go func() { defer wg.Done(); items, e := claimStore.ClaimOutboundDue(ctx, 1); results <- items; errs <- e }()
	}
	wg.Wait()
	close(results)
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	var old *storage.OutboundItem
	count := 0
	for items := range results {
		count += len(items)
		if len(items) > 0 {
			old = items[0]
		}
	}
	if count != 1 || old.LeaseToken == "" {
		t.Fatalf("claims=%d", count)
	}
	if e := st.DeleteOutbound(ctx, it.ID); !errors.Is(e, storage.ErrOutboundBusy) {
		t.Fatal("admin deleted active send", e)
	}
	if e := st.RescheduleOutbound(ctx, it.ID, 0, time.Now(), ""); !errors.Is(e, storage.ErrOutboundBusy) {
		t.Fatal("admin retried active send", e)
	}
	if err = st.RenewOutboundLease(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, err = st.DB().Exec(`UPDATE outbound_queue SET lease_until=0 WHERE id=`+placeholder, it.ID); err != nil {
		t.Fatal(err)
	}
	if e := st.AckOutbound(ctx, old); !errors.Is(e, storage.ErrJobLease) {
		t.Fatal("expired ACK", e)
	}
	current, err := st.ClaimOutboundDue(ctx, 1)
	if err != nil || len(current) != 1 {
		t.Fatal(err, len(current))
	}
	if current[0].LeaseToken == old.LeaseToken {
		t.Fatal("lease token reused")
	}
	checks := []error{st.RenewOutboundLease(ctx, old), st.AckOutbound(ctx, old), st.RetryOutbound(ctx, old, 99, time.Now(), "stale"), st.FailOutbound(ctx, old, nil, "")}
	for _, e := range checks {
		if !errors.Is(e, storage.ErrJobLease) {
			t.Fatal("stale worker mutated successor", e)
		}
	}
	if err = st.RetryOutbound(ctx, current[0], 1, time.Now().Add(-time.Second), "retry"); err != nil {
		t.Fatal(err)
	}
	current, err = st.ClaimOutboundDue(ctx, 1)
	if err != nil || len(current) != 1 || current[0].Attempts != 1 {
		t.Fatal(err, current)
	}
	if err = st.FailOutbound(ctx, current[0], nil, ""); err != nil {
		t.Fatal(err)
	}
	if n, e := st.CountOutbound(ctx); e != nil || n != 0 {
		t.Fatal(n, e)
	}
}

func TestOutboundDSNHandoffPostgres(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	testOutboundDSN(t, st)
}
func TestOutboundDSNHandoffSQLite(t *testing.T) {
	st, e := storage.Open(context.Background(), config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "dsn.db")}})
	if e != nil {
		t.Fatal(e)
	}
	defer st.Close()
	testOutboundDSN(t, st)
}
func testOutboundDSN(t *testing.T, st storage.Driver) {
	ctx := context.Background()
	tenant, e := st.CreateTenant(ctx, "dsn")
	if e != nil {
		t.Fatal(e)
	}
	dom, e := st.CreateDomain(ctx, tenant.ID, "dsn.test")
	if e != nil {
		t.Fatal(e)
	}
	user, e := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: dom.ID, Email: "sender@dsn.test", LocalPart: "sender", Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	_, e = st.EnqueueOutbound(ctx, &storage.OutboundItem{EnvelopeFrom: user.Email, EnvelopeTo: "remote@example.net", Data: []byte("original")})
	if e != nil {
		t.Fatal(e)
	}
	items, e := st.ClaimOutboundDue(ctx, 1)
	if e != nil || len(items) != 1 {
		t.Fatal(e, len(items))
	}
	if e = st.FailOutbound(ctx, items[0], nil, "mailer-daemon@dsn.test"); e == nil {
		t.Fatal("missing DSN accepted")
	}
	if n, e := st.CountOutbound(ctx); e != nil || n != 1 {
		t.Fatal("failure did not roll back", n, e)
	}
	if _, e = st.ClaimCalendarDelivery(ctx); e != storage.ErrNotFound {
		t.Fatal("partial handoff", e)
	}
	// Force the delete to fail after inserting the DSN: both operations must roll back.
	if _, e = st.DB().Exec(`CREATE TABLE outbound_failure_blocker(id TEXT REFERENCES outbound_queue(id))`); e != nil {
		t.Fatal(e)
	}
	if _, e = st.DB().Exec(`INSERT INTO outbound_failure_blocker SELECT id FROM outbound_queue`); e != nil {
		t.Fatal(e)
	}
	if e = st.FailOutbound(ctx, items[0], []byte("dsn"), "mailer-daemon@dsn.test"); e == nil {
		t.Fatal("expected delete constraint failure")
	}
	if n, e := st.CountOutbound(ctx); e != nil || n != 1 {
		t.Fatal("failed delete lost source", n, e)
	}
	if _, e = st.ClaimCalendarDelivery(ctx); e != storage.ErrNotFound {
		t.Fatal("DSN survived rollback", e)
	}
	if _, e = st.DB().Exec(`DROP TABLE outbound_failure_blocker`); e != nil {
		t.Fatal(e)
	}
	raw := []byte("Subject: Undelivered\r\n\r\nfailed")
	if e = st.FailOutbound(ctx, items[0], raw, "mailer-daemon@dsn.test"); e != nil {
		t.Fatal(e)
	}
	if n, e := st.CountOutbound(ctx); e != nil || n != 0 {
		t.Fatal(n, e)
	}
	if e = st.FailOutbound(ctx, items[0], raw, "mailer-daemon@dsn.test"); !errors.Is(e, storage.ErrJobLease) {
		t.Fatal("replayed failure", e)
	}
	job, e := st.ClaimCalendarDelivery(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if job.RecipientUserID != user.ID || job.OriginJSON != storage.OutboundDSNOrigin || string(job.Data) != string(raw) {
		t.Fatalf("bad handoff: %+v", job)
	}
	if _, e = st.ClaimCalendarDelivery(ctx); e != storage.ErrNotFound {
		t.Fatal("duplicate DSN", e)
	}
}

func stPath(st storage.Driver, t *testing.T) string {
	t.Helper()
	var seq int
	var name, path string
	if e := st.DB().QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); e != nil {
		t.Fatal(e)
	}
	return path
}
