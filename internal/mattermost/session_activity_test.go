package mattermost

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func activityFixture(t *testing.T, driver string) (*fixture, func(string, ...any)) {
	t.Helper()
	var f *fixture
	if driver == "postgres" {
		st, _ := postgresfixture.Open(t)
		f = setupStore(t, st)
	} else {
		f = setup(t)
	}
	for _, token := range f.tokens {
		if _, err := f.api.authenticate(t.Context(), token); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if driver == "postgres" {
			for n := 1; strings.Contains(query, "?"); n++ {
				query = strings.Replace(query, "?", "$"+strconv.Itoa(n), 1)
			}
		}
		if _, err := f.store.DB().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	return f, exec
}

func TestSessionActivityMinuteExpiryAndBatching(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			f, exec := activityFixture(t, driver)
			ctx := t.Context()
			now := time.Now().UnixMilli()
			ids := make([]string, len(f.tokens))
			expires := make([]int64, len(ids))
			before := []int64{now - 120000, now - 1000, now - 180000, now - 240000}
			for i, token := range f.tokens {
				backing, err := f.store.GetOAuthTokenByAccess(ctx, token)
				if err != nil {
					t.Fatal(err)
				}
				ids[i] = backing.ID
				session, err := f.api.chat.Session(ctx, backing.ID)
				if err != nil {
					t.Fatal(err)
				}
				expires[i] = session.ExpiresAt
				if i == 2 {
					expires[i] = now - 1
				}
				exec(`UPDATE chat_sessions SET last_activity_at=?,expires_at=? WHERE session_id=?`, before[i], expires[i], ids[i])
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if err := f.api.chat.TouchSession(cancelled, ids[0], now); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled touch: %v", err)
			}
			if driver == "postgres" {
				exec(`CREATE TABLE activity_write_statements(n BIGSERIAL PRIMARY KEY)`)
				exec(`CREATE FUNCTION record_activity_update() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO activity_write_statements DEFAULT VALUES; RETURN NULL; END $$`)
				exec(`CREATE TRIGGER record_activity AFTER UPDATE ON chat_sessions FOR EACH STATEMENT EXECUTE FUNCTION record_activity_update()`)
			}
			const callers = 384
			start := make(chan struct{})
			failures := make(chan error, callers)
			var wg sync.WaitGroup
			for i := 0; i < callers; i++ {
				wg.Add(1)
				go func(i int) { defer wg.Done(); <-start; failures <- f.api.chat.TouchSession(ctx, ids[i%len(ids)], now) }(i)
			}
			close(start)
			wg.Wait()
			close(failures)
			for err := range failures {
				if err != nil {
					t.Fatal(err)
				}
			}
			for i, id := range ids {
				session, err := f.api.chat.Session(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				want := before[i]
				if i == 0 || i == 3 {
					want = now
				}
				if session.LastActivityAt != want || session.ExpiresAt != expires[i] {
					t.Fatalf("session %d: activity=%d want %d, expiry=%d want %d", i, session.LastActivityAt, want, session.ExpiresAt, expires[i])
				}
			}
			if _, err := f.api.authenticate(ctx, f.tokens[2]); err == nil {
				t.Fatal("expired native session revived")
			}
			if driver == "postgres" {
				var statements int
				if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM activity_write_statements`).Scan(&statements); err != nil {
					t.Fatal(err)
				}
				if statements >= callers {
					t.Fatalf("writes did not coalesce: %d for %d callers", statements, callers)
				}
				t.Logf("%d callers coalesced into %d UPDATE statements", callers, statements)
				// A later ineligible timestamp must not hide an eligible touch of the same ID.
				exec(`UPDATE chat_sessions SET last_activity_at=? WHERE session_id=?`, before[0], ids[0])
				start = make(chan struct{})
				failures = make(chan error, callers)
				for i := 0; i < callers; i++ {
					wg.Add(1)
					go func(i int) {
						defer wg.Done()
						<-start
						at := now
						if i%2 == 0 {
							at = expires[0] + 1
						}
						failures <- f.api.chat.TouchSession(ctx, ids[0], at)
					}(i)
				}
				close(start)
				wg.Wait()
				close(failures)
				for err := range failures {
					if err != nil {
						t.Fatal(err)
					}
				}
				session, err := f.api.chat.Session(ctx, ids[0])
				if err != nil || session.LastActivityAt != now || session.ExpiresAt != expires[0] {
					t.Fatalf("duplicate eligible/expired timestamps: %+v %v", session, err)
				}
			}
			// A cancelled pending group must not poison a later live group.
			for range 4 {
				short, cancel := context.WithTimeout(ctx, time.Microsecond)
				_ = f.api.chat.TouchSession(short, ids[0], now)
				cancel()
			}
			if err := f.api.chat.TouchSession(ctx, ids[3], now+1); err != nil {
				t.Fatal("cancelled group poisoned live touch", err)
			}
		})
	}
}

func TestPostgresSessionActivityFailureAndRecovery(t *testing.T) {
	f, exec := activityFixture(t, "postgres")
	ctx := t.Context()
	backing, err := f.store.GetOAuthTokenByAccess(ctx, f.tokens[0])
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	old := now - 120000
	exec(`UPDATE chat_sessions SET last_activity_at=? WHERE session_id=?`, old, backing.ID)
	exec(`CREATE FUNCTION fail_activity_update() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'activity fixture failure'; END $$`)
	exec(`CREATE TRIGGER fail_activity BEFORE UPDATE ON chat_sessions FOR EACH STATEMENT EXECUTE FUNCTION fail_activity_update()`)
	const callers = 64
	start := make(chan struct{})
	results := make(chan error, callers)
	for range callers {
		go func() { <-start; results <- f.api.chat.TouchSession(ctx, backing.ID, now) }()
	}
	close(start)
	for range callers {
		if err := <-results; err == nil {
			t.Fatal("failed activity write reported success")
		}
	}
	session, err := f.api.chat.Session(ctx, backing.ID)
	if err != nil || session.LastActivityAt != old {
		t.Fatal("failed statement changed activity", err)
	}
	exec(`DROP TRIGGER fail_activity ON chat_sessions`)
	if err := f.api.chat.TouchSession(ctx, backing.ID, now); err != nil {
		t.Fatal("write error poisoned subsequent batch", err)
	}
	session, err = f.api.chat.Session(ctx, backing.ID)
	if err != nil || session.LastActivityAt != now {
		t.Fatal("recovered touch missing", err)
	}
}

func TestSocketActivityOnlyAfterPolicyApproval(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			f, exec := activityFixture(t, driver)
			ctx := t.Context()
			backing, err := f.store.GetOAuthTokenByAccess(ctx, f.tokens[0])
			if err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-2 * time.Minute).UnixMilli()
			exec(`UPDATE chat_sessions SET last_activity_at=? WHERE session_id=?`, old, backing.ID)
			f.api.policy.Defaults.Enabled = false
			if _, _, err := f.api.socketDelivery(ctx, f.tokens[0], ""); err == nil {
				t.Fatal("disabled policy accepted")
			}
			session, err := f.api.chat.Session(ctx, backing.ID)
			if err != nil || session.LastActivityAt != old {
				t.Fatal("denied delivery touched activity", err)
			}
			f.api.policy.Defaults.Enabled = true
			if _, _, err := f.api.socketDelivery(ctx, f.tokens[0], ""); err != nil {
				t.Fatal(err)
			}
			session, err = f.api.chat.Session(ctx, backing.ID)
			if err != nil || session.LastActivityAt <= old {
				t.Fatal("approved delivery did not touch", err)
			}
		})
	}
}

// A session may expire while its batched UPDATE waits for a row lock. Neither
// transport may authorize delivery based only on the timestamp before that wait.
func TestPostgresSessionExpiryWhileActivityBlocked(t *testing.T) {
	for _, transport := range []string{"websocket", "rest"} {
		t.Run(transport, func(t *testing.T) {
			f, exec := activityFixture(t, "postgres")
			ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
			defer cancel()
			backing, err := f.store.GetOAuthTokenByAccess(ctx, f.tokens[0])
			if err != nil {
				t.Fatal(err)
			}
			expiry := time.Now().Add(2 * time.Second).UnixMilli()
			exec(`UPDATE chat_sessions SET last_activity_at=?,expires_at=? WHERE session_id=?`, expiry-180000, expiry, backing.ID)
			lock, err := f.store.DB().BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback()
			var id string
			if err = lock.QueryRowContext(ctx, `SELECT session_id FROM chat_sessions WHERE session_id=$1 FOR UPDATE`, backing.ID).Scan(&id); err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			go func() {
				if transport == "websocket" {
					_, _, err := f.api.socketDelivery(ctx, f.tokens[0], "")
					result <- err
				} else {
					_, err := f.api.authenticate(ctx, f.tokens[0])
					result <- err
				}
			}()
			blocked := false
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if err = f.store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE 'UPDATE chat_sessions AS cs%')`).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if !blocked {
				t.Fatal("activity UPDATE did not reach the row lock before expiry")
			}
			time.Sleep(time.Until(time.UnixMilli(expiry)) + 20*time.Millisecond)
			if err = lock.Commit(); err != nil {
				t.Fatal(err)
			}
			want := auth.ErrTokenExpired
			if transport == "websocket" {
				want = chat.ErrForbidden
			}
			if err = <-result; !errors.Is(err, want) {
				t.Fatalf("expired %s session accepted or wrong error: %v", transport, err)
			}
			session, err := f.api.chat.Session(ctx, backing.ID)
			if err != nil || session.ExpiresAt != expiry {
				t.Fatal("activity extended session expiry", err)
			}
		})
	}
}
