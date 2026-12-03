package webpush

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tayga/tms/internal/notify"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func pushClusterFixture(t *testing.T, driver string) (*Service, *Service, string) {
	t.Helper()
	ctx := context.Background()
	user := "alice"
	var a *Service
	if driver == "sqlite" {
		a = testService(t)
	} else {
		st, _ := postgresfixture.Open(t)
		org, err := st.CreateTenant(ctx, "push")
		if err != nil {
			t.Fatal(err)
		}
		dom, err := st.CreateDomain(ctx, org.ID, "push.test")
		if err != nil {
			t.Fatal(err)
		}
		u, err := st.CreateUser(ctx, &storage.User{TenantID: org.ID, DomainID: dom.ID, Email: "u@push.test", LocalPart: "u", Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		user = u.ID
		a, err = New(ctx, st.(*storage.Store), "push.test")
		if err != nil {
			t.Fatal(err)
		}
	}
	dialect := storage.DialectSQLite
	if driver == "postgres" {
		dialect = storage.DialectPostgres
	}
	b, err := New(ctx, storage.NewSQLStore(a.db, dialect), "push.test")
	if err != nil {
		t.Fatal(err)
	}
	return a, b, user
}

func TestPushClaimsAndStaleAcknowledgements(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			a, b, user := pushClusterFixture(t, driver)
			ctx := context.Background()
			sub := subscription(t)
			if err := a.Subscribe(ctx, user, sub); err != nil {
				t.Fatal(err)
			}
			if err := a.Enqueue(user, notify.Event{ID: "claimed-once", Kind: notify.KindMail}); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			var count atomic.Int32
			var first atomic.Pointer[deliveryJob]
			for i := range 16 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					s := a
					if i%2 == 1 {
						s = b
					}
					j, err := s.claim(ctx)
					if err == nil {
						count.Add(1)
						first.Store(j)
					} else if err != sql.ErrNoRows {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			if count.Load() != 1 {
				t.Fatalf("concurrent claims: %d", count.Load())
			}
			old := first.Load()
			if _, err := a.db.Exec(a.query(`UPDATE webpush_jobs SET lease_until=0 WHERE id=?`), old.id); err != nil {
				t.Fatal(err)
			}
			fresh, err := b.claim(ctx)
			if err != nil || fresh.token == old.token {
				t.Fatalf("lease not transferred: %+v %v", fresh, err)
			}
			if err = a.finish(ctx, old, true, true); err != nil {
				t.Fatal(err)
			}
			var token string
			var subscriptions int
			if err = a.db.QueryRow(a.query(`SELECT lease_token FROM webpush_jobs WHERE id=?`), fresh.id).Scan(&token); err != nil || token != fresh.token {
				t.Fatalf("stale ack removed new job: %s %v", token, err)
			}
			if err = a.db.QueryRow(`SELECT count(*) FROM webpush_subscriptions`).Scan(&subscriptions); err != nil || subscriptions != 1 {
				t.Fatalf("stale 410 removed subscription: %d %v", subscriptions, err)
			}
			if err = b.finish(ctx, fresh, false, false); err != nil {
				t.Fatal(err)
			}
			if err = a.finish(ctx, old, false, false); err != nil {
				t.Fatal(err)
			}
			var attempts int
			if err = a.db.QueryRow(a.query(`SELECT attempts,lease_token FROM webpush_jobs WHERE id=?`), fresh.id).Scan(&attempts, &token); err != nil || attempts != 1 || token != "" {
				t.Fatalf("stale retry changed queue: %d %q %v", attempts, token, err)
			}
			if _, err = a.db.Exec(`UPDATE webpush_jobs SET next_attempt=0`); err != nil {
				t.Fatal(err)
			}
			final, err := b.claim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err = b.finish(ctx, final, true, true); err != nil {
				t.Fatal(err)
			}
			if err = a.db.QueryRow(`SELECT count(*) FROM webpush_subscriptions`).Scan(&subscriptions); err != nil || subscriptions != 0 {
				t.Fatalf("current 410 not applied: %d %v", subscriptions, err)
			}
		})
	}
}

func TestPushSubscriptionLimitAcrossBackends(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			a, b, user := pushClusterFixture(t, driver)
			ctx := context.Background()
			template := subscription(t)
			var wg sync.WaitGroup
			var accepted atomic.Int32
			for i := range 32 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					sub := template
					sub.Endpoint = fmt.Sprintf("https://fcm.googleapis.com/fcm/send/%d", i)
					s := a
					if i%2 == 1 {
						s = b
					}
					if err := s.Subscribe(ctx, user, sub); err == nil {
						accepted.Add(1)
					} else if err.Error() != "subscription limit reached" {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			if accepted.Load() != 20 {
				t.Fatalf("accepted %d subscriptions", accepted.Load())
			}
		})
	}
}
