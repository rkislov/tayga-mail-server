package notify

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func journalFixture(t *testing.T, driver string) (storage.Driver, string, string) {
	t.Helper()
	ctx := context.Background()
	var st storage.Driver
	var dsn string
	if driver == "postgres" {
		st, dsn = postgresfixture.Open(t)
	} else {
		var err error
		st, err = storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "journal.db")}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
	}
	org, err := st.CreateTenant(ctx, "journal")
	if err != nil {
		t.Fatal(err)
	}
	dom, err := st.CreateDomain(ctx, org.ID, "journal.test")
	if err != nil {
		t.Fatal(err)
	}
	user, err := st.CreateUser(ctx, &storage.User{TenantID: org.ID, DomainID: dom.ID, Email: "u@journal.test", LocalPart: "u", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return st, dsn, user.ID
}

func TestNotificationJournalConcurrentCommitAndReplay(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			st, _, user := journalFixture(t, driver)
			ctx := context.Background()
			if _, err := st.DB().Exec(`INSERT INTO webpush_subscriptions(endpoint,user_id,subscription) VALUES('test-endpoint',$1,'{}')`, user); err != nil {
				t.Fatal(err)
			}
			j := &Journal{Store: st, Hub: NewHub()}
			var wg sync.WaitGroup
			for range 16 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := j.Publish(ctx, user, Event{ID: "same-event", Kind: KindMail, Title: "private title", Body: "private body"}); err != nil {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			rows, err := st.ListUserNotifications(ctx, user, 0, 100)
			if err != nil || len(rows) != 1 || rows[0].Sequence != 1 {
				t.Fatalf("idempotency: %+v %v", rows, err)
			}
			var count int
			var payload string
			if err = st.DB().QueryRow(`SELECT count(*),min(payload) FROM webpush_jobs`).Scan(&count, &payload); err != nil || count != 1 || strings.Contains(payload, "private") {
				t.Fatalf("push privacy/dedup: %d %s %v", count, payload, err)
			}
			for i := range 32 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := j.Publish(ctx, user, Event{ID: fmt.Sprintf("event-%d", i), Kind: KindSystem}); err != nil {
						t.Error(err)
					}
				}()
			}
			done := make(chan struct{})
			go func() { wg.Wait(); close(done) }()
			after := int64(1)
			deadline := time.Now().Add(5 * time.Second)
			for after < 33 && time.Now().Before(deadline) {
				batch, err := st.ListUserNotifications(ctx, user, after, 3)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range batch {
					if row.Sequence != after+1 {
						t.Fatalf("late commit skipped: %d -> %d", after, row.Sequence)
					}
					after = row.Sequence
				}
				time.Sleep(time.Millisecond)
			}
			<-done
			if after != 33 {
				t.Fatalf("missing committed notifications: %d", after)
			}
			foreign, err := st.ListUserNotifications(ctx, "different-user", -1, 100)
			if err != nil || len(foreign) != 0 {
				t.Fatalf("foreign notifications: %+v %v", foreign, err)
			}
			for i := range storage.NotificationRetention + 5 {
				if err = j.Publish(ctx, user, Event{ID: fmt.Sprintf("retained-%d", i)}); err != nil {
					t.Fatal(err)
				}
			}
			rows, err = st.ListUserNotifications(ctx, user, 0, storage.NotificationRetention)
			if err != nil || len(rows) != storage.NotificationRetention || rows[0].Sequence <= 1 {
				t.Fatalf("retention: %d %v", len(rows), err)
			}
			last := rows[len(rows)-1].Sequence
			if _, err = st.DB().Exec(`DROP TABLE webpush_jobs`); err != nil {
				t.Fatal(err)
			}
			if err = j.Publish(ctx, user, Event{ID: "must-rollback"}); err == nil {
				t.Fatal("outbox failure hidden")
			}
			rows, err = st.ListUserNotifications(ctx, user, last, 10)
			if err != nil || len(rows) != 0 {
				t.Fatalf("journal committed without outbox: %+v %v", rows, err)
			}
			var sequence int64
			if err = st.DB().QueryRow(`SELECT last_sequence FROM notification_sequences WHERE user_id=$1`, user).Scan(&sequence); err != nil || sequence != last {
				t.Fatalf("failed append advanced cursor: %d %v", sequence, err)
			}
		})
	}
}

func TestNotificationBusAcrossBackendsAndSchemaIsolation(t *testing.T) {
	st, dsn, user := journalFixture(t, "postgres")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &Journal{Store: st, Hub: NewHub()}
	b := &Journal{Store: st, Hub: NewHub()}
	if err := a.Start(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	pulses, unsubscribe := b.Hub.Subscribe(user)
	defer unsubscribe()
	if err := a.Publish(ctx, user, Event{ID: "cross-node", Title: "private"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pulses:
	case <-time.After(3 * time.Second):
		t.Fatal("other backend did not receive wakeup")
	}
	rows, err := st.ListUserNotifications(ctx, user, 0, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("committed event unavailable: %+v %v", rows, err)
	}
	// NOTIFY is database-wide; an unrelated schema must not wake this user's stream.
	if _, err = st.DB().Exec(`SELECT pg_notify('tayga_notifications','different-schema' || E'\t' || $1)`, user); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pulses:
		t.Fatal("foreign schema wakeup accepted")
	case <-time.After(100 * time.Millisecond):
	}
	b.Hub.Reset()
	unsubscribe()
	next, stop := b.Hub.Subscribe(user)
	defer stop()
	b.Hub.Pulse(user)
	select {
	case <-next:
	case <-time.After(time.Second):
		t.Fatal("new stream lost after reset")
	}
}

func TestConcurrentTaskOutboxDispatchUsesOneJournalEvent(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			st, _, recipient := journalFixture(t, driver)
			ctx := context.Background()
			user, err := st.GetUserByID(ctx, recipient)
			if err != nil {
				t.Fatal(err)
			}
			author, err := st.CreateUser(ctx, &storage.User{TenantID: user.TenantID, DomainID: user.DomainID, Email: "author@journal.test", LocalPart: "author", Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			task := storage.Task{Title: "private task", Body: "private body", AssigneeID: recipient}
			if err = st.SaveTask(ctx, author.ID, &task); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			for range 16 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					hub := NewHub()
					journal := &Journal{Store: st, Hub: hub}
					hub.SetSink(func(user string, event Event) error { return journal.Publish(ctx, user, event) })
					loop := &TaskLoop{Store: st, Hub: hub}
					if err := loop.drain(ctx); err != nil {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			rows, err := st.ListUserNotifications(ctx, recipient, 0, 100)
			if err != nil || len(rows) != 1 {
				t.Fatalf("duplicate task journal entries: %d %v", len(rows), err)
			}
			pending, err := st.PendingTaskNotifications(ctx)
			if err != nil || len(pending) != 0 {
				t.Fatalf("source outbox not acknowledged: %d %v", len(pending), err)
			}
		})
	}
}
