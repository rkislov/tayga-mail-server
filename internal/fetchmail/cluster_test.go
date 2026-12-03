package fetchmail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestConcurrentLeasedCollectionCommitsRecordOneUID(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	driver, dsn := postgresfixture.Open(t)
	cfg := config.Default()
	cfg.Storage = config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: dsn}}
	cfg.Server.SecretsKey = "lease-commit-test-key"
	cfg.Mailstore.Root = filepath.Join(t.TempDir(), "mail")
	tenant, err := driver.CreateTenant(ctx, "leases")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := driver.CreateDomain(ctx, tenant.ID, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	u, err := driver.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "owner@example.com", LocalPart: "owner", Enabled: true, AuthSource: "local"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), driver, mailstore.New(cfg.Mailstore.Root))
	if err != nil {
		t.Fatal(err)
	}
	save(t, s, u, "pop3")
	a, err := s.claim(ctx)
	if err != nil || a == nil {
		t.Fatalf("source claim: %v", err)
	}
	box, err := driver.EnsureMailbox(ctx, u.ID, "Imported", s.ms.UserRoot(u.Email))
	if err != nil {
		t.Fatal(err)
	}
	var successes atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			_, e := driver.(*storage.Store).InsertCollectedMessageLeased(ctx, &storage.Message{MailboxID: box.ID, FilePath: fmt.Sprintf("test-message-%d", i)}, a.ID, "same-remote-uid", a.LeaseToken)
			if e == nil {
				successes.Add(1)
			} else if !errors.Is(e, storage.ErrCollectedDuplicate) {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	messages, err := driver.ListMessages(ctx, box.ID)
	if err != nil || len(messages) != 1 || successes.Load() != 1 {
		t.Fatalf("duplicate committed UID: messages=%d successes=%d err=%v", len(messages), successes.Load(), err)
	}
	var receipts int
	if err = driver.DB().QueryRowContext(ctx, `SELECT count(*) FROM mail_source_receipts WHERE source_id=$1`, a.ID).Scan(&receipts); err != nil || receipts != 1 {
		t.Fatalf("receipt count=%d err=%v", receipts, err)
	}
}

func TestClusterCollectionOwnershipLeasesAndRecovery(t *testing.T) {
	ctx := context.Background()
	driver, dsn := postgresfixture.Open(t)
	d := &cluster.Directory{DB: driver.DB(), Timeout: time.Minute}
	if err := d.Init(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Storage = config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: dsn}}
	cfg.Server.SecretsKey = "collector-cluster-shared-key"
	cfg.Mailstore.Root = filepath.Join(t.TempDir(), "mail")
	tenant, err := driver.CreateTenant(ctx, "collection")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := driver.CreateDomain(ctx, tenant.ID, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	createUser := func(name string) *storage.User {
		t.Helper()
		u, e := driver.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: name + "@example.com", LocalPart: name, Enabled: true, AuthSource: "local"})
		if e != nil {
			t.Fatal(e)
		}
		if _, e = d.Resolve(ctx, "mail:"+u.ID); e != nil {
			t.Fatal(e)
		}
		return u
	}
	node := func(id string) cluster.Node {
		t.Helper()
		n := cluster.Node{ID: id, Incarnation: uuid.NewString(), URL: "https://" + id + ":8443", Capacity: 1}
		if e := d.Register(ctx, n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	service := func(n cluster.Node) *Service {
		t.Helper()
		s, e := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), driver, mailstore.New(cfg.Mailstore.Root))
		if e != nil {
			t.Fatal(e)
		}
		gate := cluster.WriterGate{Directory: d, Node: n, Resolve: func(ctx context.Context, id string) (cluster.Route, error) { return d.Resolve(ctx, "mail:"+id) }}
		if e = s.SetClusterOwner(n, gate); e != nil {
			t.Fatal(e)
		}
		return s
	}
	a := node("a")
	sa := service(a)
	// More overdue sources than one claim page, all owned by a different node.
	for i := range 21 {
		u := createUser(fmt.Sprintf("backlog-%02d", i))
		for range 5 {
			save(t, sa, u, "pop3")
		}
	}
	if _, err = driver.DB().Exec(`UPDATE mail_sources SET next_run=-1`); err != nil {
		t.Fatal(err)
	}
	b := node("b")
	sb := service(b)
	bob := createUser("bob")
	bobSource := save(t, sb, bob, "pop3")
	claimedB, err := sb.claim(ctx)
	if err != nil || claimedB == nil || claimedB.ID != bobSource.ID {
		t.Fatalf("foreign backlog starved healthy collector: %+v %v", claimedB, err)
	}
	if another, e := sb.claim(ctx); e != nil || another != nil {
		t.Fatalf("active source lease claimed twice: %+v %v", another, e)
	}
	var retrieved atomic.Int32
	mockDial(sb, popServer(&retrieved, true))
	sb.run(ctx, claimedB)
	box, err := driver.GetMailbox(ctx, bob.ID, "Imported")
	if err != nil {
		t.Fatal(err)
	}
	assertCount := func(boxID string, want int) {
		t.Helper()
		messages, e := driver.ListMessages(ctx, boxID)
		if e != nil || len(messages) != want {
			t.Fatalf("collection count=%d want=%d err=%v", len(messages), want, e)
		}
	}
	assertCount(box.ID, 1)
	if err = sb.RunNow(ctx, bob.ID, bobSource.ID); err != nil {
		t.Fatal(err)
	}
	second, err := sb.claim(ctx)
	if err != nil || second == nil {
		t.Fatalf("scheduled repeat missing: %v", err)
	}
	sb.run(ctx, second)
	assertCount(box.ID, 1)
	if retrieved.Load() != 1 {
		t.Fatal("repeat collection fetched a previously committed UID")
	}

	if err = sb.RunNow(ctx, bob.ID, bobSource.ID); err != nil {
		t.Fatal(err)
	}
	stale, err := sb.claim(ctx)
	if err != nil || stale == nil {
		t.Fatalf("stale lease fixture: %v", err)
	}
	if _, err = driver.DB().Exec(`UPDATE mail_sources SET lease_token='replacement' WHERE id=$1`, stale.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = sb.deliver(ctx, stale, "stale-message", []byte(rawMessage), "", time.Now()); err == nil {
		t.Fatal("stale worker delivered mail")
	}
	store := driver.(*storage.Store)
	if _, err = store.InsertCollectedMessageLeased(ctx, &storage.Message{MailboxID: box.ID, FilePath: "unused"}, stale.ID, "stale-commit", stale.LeaseToken); !errors.Is(err, storage.ErrCollectionLeaseExpired) {
		t.Fatalf("stale commit accepted: %v", err)
	}
	other, err := driver.GetUserByEmail(ctx, "backlog-00@example.com")
	if err != nil {
		t.Fatal(err)
	}
	otherBox, err := driver.EnsureMailbox(ctx, other.ID, "Imported", "unused")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.InsertCollectedMessageLeased(ctx, &storage.Message{MailboxID: otherBox.ID, FilePath: "unused"}, stale.ID, "wrong-owner", "replacement"); !errors.Is(err, storage.ErrCollectionLeaseExpired) {
		t.Fatalf("lease used for another account: %v", err)
	}
	if _, err = driver.DB().Exec(`UPDATE mail_sources SET lease_until=0 WHERE id=$1`, stale.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.InsertCollectedMessageLeased(ctx, &storage.Message{MailboxID: box.ID, FilePath: "unused"}, stale.ID, "expired-commit", "replacement"); !errors.Is(err, storage.ErrCollectionLeaseExpired) {
		t.Fatalf("expired commit accepted: %v", err)
	}
	assertCount(box.ID, 1)
	if _, err = driver.DB().Exec(`UPDATE mail_sources SET enabled=0 WHERE id=$1`, stale.ID); err != nil {
		t.Fatal(err)
	}

	claimedA, err := sa.claim(ctx)
	if err != nil || claimedA == nil {
		t.Fatalf("first owner did not claim its sources: %v", err)
	}
	if _, err = driver.DB().Exec(`UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '10 minutes' WHERE node_id=$1`, a.ID); err != nil {
		t.Fatal(err)
	}
	if job, e := sb.claim(ctx); e != nil || job != nil {
		t.Fatalf("collector transferred before fencing: %+v %v", job, e)
	}
	if _, _, e := sa.collect(ctx, claimedA, false); e == nil {
		t.Fatal("expired owner started remote collection")
	}
	if err = d.Fence(ctx, a.ID, a.Incarnation, "test: old worker stopped"); err != nil {
		t.Fatal(err)
	}
	route, err := d.Resolve(ctx, "mail:"+claimedA.UserID)
	if err != nil || route.NodeID != b.ID {
		t.Fatalf("recovery owner: %+v %v", route, err)
	}
	// Fencing does not skip the outstanding job lease; expiry is independent.
	if job, e := sb.claim(ctx); e != nil || (job != nil && job.ID == claimedA.ID) {
		t.Fatalf("active old job lease ignored: %+v %v", job, e)
	}
	if _, err = driver.DB().Exec(`UPDATE mail_sources SET lease_until=0 WHERE user_id=$1`, claimedA.UserID); err != nil {
		t.Fatal(err)
	}
	recovered, err := sb.claim(ctx)
	if err != nil || recovered == nil || recovered.UserID != claimedA.UserID {
		t.Fatalf("collector did not recover source: %+v %v", recovered, err)
	}
	sb.run(ctx, recovered)
	recoveredBox, err := driver.GetMailbox(ctx, claimedA.UserID, "Imported")
	if err != nil {
		t.Fatal(err)
	}
	assertCount(recoveredBox.ID, 1)
}
