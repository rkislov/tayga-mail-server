// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func capacityDB(t *testing.T) *sql.DB {
	t.Helper()
	st, _ := postgresfixture.Open(t)
	db := st.DB()
	if _, err := db.ExecContext(t.Context(), ClusterCapacitySchema); err != nil {
		t.Fatal(err)
	}
	return db
}

// One isolated Service per command, just like the transaction handler.
func capacityService(t *testing.T, capacity int, origins ...string) *Service {
	t.Helper()
	s := &Service{ctx: t.Context(), rooms: map[string]*meetingRoom{}, roomCapacity: min(Capacity, capacity)}
	for _, origin := range origins {
		s.nodes = append(s.nodes, &mediaNode{client: meetingmedia.Client{Origin: origin}, capacity: capacity})
	}
	return s
}

func capacitySave(ctx context.Context, db *sql.DB, s *Service, tenant, room string, exclusive bool, limit int) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.saveClusterCapacity(ctx, tx, tenant, room, exclusive, limit); err != nil {
		return err
	}
	return tx.Commit()
}

func capacityJoin(t *testing.T, s *Service, tenant, room string, webinar bool) Join {
	t.Helper()
	owner := Account{TenantID: tenant, UserID: "host"}
	if _, err := s.EnsureRoom(owner, room, CreateOptions{Title: room, Webinar: webinar}); err != nil {
		t.Fatal(err)
	}
	joined, err := s.Join(owner, room)
	if err != nil {
		t.Fatal(err)
	}
	return joined
}

func assertCapacity(t *testing.T, db *sql.DB, wantRows, wantSlots int) {
	t.Helper()
	var rows, slots int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*),coalesce(sum(slots),0) FROM dynamic_cluster_sfu_reservations`).Scan(&rows, &slots); err != nil {
		t.Fatal(err)
	}
	if rows != wantRows || slots != wantSlots {
		t.Fatalf("got %d reservations, %d slots; want %d/%d", rows, slots, wantRows, wantSlots)
	}
}

func TestClusterCapacityCompetingAdmissions(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		byTenant, exclusive, audience bool
		capacity, limit, cost         int
	}{
		{"last_stage", false, false, false, 20, 0, 20},
		{"different_nodes_same_tenant", true, false, false, 100, 20, 20},
		{"exclusive_webinar", false, true, false, 100, 0, 1},
		{"last_audience_slot", false, false, true, 6, 0, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := capacityDB(t)
			ctx := t.Context()
			// Both coordinators see free capacity and stage a join before
			// either can save. The losing transaction must leave no rows.
			start := make(chan struct{})
			results := make(chan error, 2)
			for i, origin := range []string{"https://one.test", "https://ONE.test:443"} {
				tenant, room := fmt.Sprint("tenant-", i), fmt.Sprint("room-", i)
				if tc.byTenant {
					tenant = "shared"
					origin = fmt.Sprintf("https://sfu-%d.test", i)
				}
				s := capacityService(t, tc.capacity, origin)
				if tc.audience {
					// Two webinar stages and three viewers hold five of six
					// seats. Two users now compete for the final audience seat.
					capacityJoin(t, s, tenant, room, true)
					if i == 0 {
						for j := range 3 {
							if _, err := s.Join(Account{TenantID: tenant, UserID: fmt.Sprint(j)}, room); err != nil {
								t.Fatal(err)
							}
						}
					}
					if err := capacitySave(ctx, db, s, tenant, room, false, 0); err != nil {
						t.Fatal(err)
					}
				}
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err = s.prepareClusterCapacity(ctx, tx, tenant, room, tc.exclusive, tc.limit); err != nil {
					t.Fatal(err)
				}
				if tc.audience {
					if _, err = s.Join(Account{TenantID: tenant, UserID: "next"}, room); err != nil {
						t.Fatal(err)
					}
				} else {
					capacityJoin(t, s, tenant, room, tc.exclusive)
				}
				go func() {
					defer tx.Rollback()
					<-start
					e := s.saveClusterCapacity(ctx, tx, tenant, room, tc.exclusive, tc.limit)
					if e == nil {
						e = tx.Commit()
					} else {
						_ = tx.Rollback()
					}
					results <- e
				}()
			}
			close(start)
			success, limited := 0, 0
			for range 2 {
				switch err := <-results; {
				case err == nil:
					success++
				case errors.Is(err, ErrLimit):
					limited++
				default:
					t.Fatal(err)
				}
			}
			if success != 1 || limited != 1 {
				t.Fatalf("winners=%d limited=%d", success, limited)
			}
			if tc.audience {
				assertCapacity(t, db, 6, tc.cost)
			} else {
				assertCapacity(t, db, 1, tc.cost)
			}
		})
	}
}

func TestClusterCapacityWebinarSessionsAndExpiry(t *testing.T) {
	db := capacityDB(t)
	ctx := t.Context()
	s := capacityService(t, 20, "https://a.test", "https://b.test")
	host := capacityJoin(t, s, "t", "event", true)
	room := s.rooms["event"]
	save := func() {
		t.Helper()
		if err := capacitySave(ctx, db, s, "t", "event", true, 0); err != nil {
			t.Fatal(err)
		}
	}
	save()
	assertCapacity(t, db, 1, 1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = s.prepareClusterCapacity(ctx, tx, "t", "event", true, 0); err != nil {
		t.Fatal(err)
	}
	viewer, err := s.Join(Account{TenantID: "t", UserID: "audience"}, "event")
	if err != nil || viewer.Slot != -1 || room.members[viewer.Session].node != room.stage {
		t.Fatal(viewer, err)
	}
	if err = s.saveClusterCapacity(ctx, tx, "t", "event", true, 0); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	save()
	assertCapacity(t, db, 2, 2)
	var id string
	if err = db.QueryRowContext(ctx, `SELECT session_id FROM dynamic_cluster_sfu_reservations WHERE session_id<>''`).Scan(&id); err != nil || id != viewer.Session {
		t.Fatal("wrong session", id, err)
	}

	// Exclusive means even a regular room from the same tenant cannot
	// consume these spare seats, including on an optimistic write.
	other := capacityService(t, 20, "https://a.test")
	capacityJoin(t, other, "t", "other", true)
	if err = capacitySave(ctx, db, other, "t", "other", false, 0); !errors.Is(err, ErrLimit) {
		t.Fatalf("shared exclusive SFU: %v", err)
	}
	s.detach(room, room.members[viewer.Session], time.Now())
	save()
	assertCapacity(t, db, 1, 1)

	m := room.members[host.Session]
	m.ready = true
	m.expires = time.Now().Add(5 * time.Second)
	save()
	var until time.Time
	if err = db.QueryRowContext(ctx, `SELECT expires_at FROM dynamic_cluster_sfu_reservations`).Scan(&until); err != nil || until.Before(m.expires.Add(clusterMediaGrace-time.Millisecond)) {
		t.Fatal("shortened media lease", until, err)
	}
	// A pending viewer keeps the stage active briefly after the last ready
	// host disconnects. The media grace must survive both removals.
	pending, err := s.Join(Account{TenantID: "t", UserID: "next"}, "event")
	if err != nil {
		t.Fatal(err)
	}
	s.detach(room, m, time.Now())
	save()
	assertCapacity(t, db, 2, 2)
	s.detach(room, room.members[pending.Session], time.Now())
	save()
	assertCapacity(t, db, 1, 1)
	if _, err = db.ExecContext(ctx, `UPDATE dynamic_cluster_sfu_reservations SET expires_at=clock_timestamp()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	// Expired capacity is immediately reusable even before physical GC.
	if err = capacitySave(ctx, db, other, "t", "other", false, 0); err != nil {
		t.Fatal(err)
	}
	if err = (&Service{}).reconcileClusterCapacity(ctx, db); err != nil {
		t.Fatal(err)
	}
	assertCapacity(t, db, 1, 1)
}

func TestClusterCapacityHealthAndRollback(t *testing.T) {
	db := capacityDB(t)
	ctx := t.Context()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" || r.Header.Get("Authorization") != "Bearer test" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"ready":true,"capacity":21,"peers":2}`)
	}))
	defer server.Close()
	s := capacityService(t, 50, server.URL)
	s.nodes[0].client.HTTP = server.Client()
	s.nodes[0].client.Token = "test"
	if err := s.reconcileClusterCapacity(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnsureRoom(Account{TenantID: "t", UserID: "owner"}, "room", CreateOptions{Title: "test"}); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = s.prepareClusterCapacity(ctx, tx, "t", "room", false, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Join(Account{TenantID: "t", UserID: "owner"}, "room"); !errors.Is(err, ErrLimit) {
		t.Fatalf("admitted above observed capacity: %v", err)
	}
	_ = tx.Rollback()
	assertCapacity(t, db, 0, 0)
	// Missing/stale observations leave the configured upper bound in force.
	if _, err = db.ExecContext(ctx, `UPDATE dynamic_cluster_sfu_nodes SET observed_at=clock_timestamp()-interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	attempt := capacityService(t, 50, server.URL)
	join := capacityJoin(t, attempt, "t", "room", false)
	attempt.rooms["room"].members[join.Session].ready = true
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = attempt.saveClusterCapacity(ctx, tx, "t", "room", false, 0); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	assertCapacity(t, db, 0, 0)
	if err = capacitySave(ctx, db, attempt, "t", "room", false, 0); err != nil {
		t.Fatal(err)
	}
	if err = s.reconcileClusterCapacity(ctx, db); err != nil {
		t.Fatal(err)
	}
	var extra int
	if err = db.QueryRowContext(ctx, `SELECT extra_peers FROM dynamic_cluster_sfu_nodes WHERE origin=$1`, strings.ToLower(server.URL)).Scan(&extra); err != nil || extra != 1 {
		t.Fatalf("unexpected unaccounted peers: %d (%v)", extra, err)
	}
	assertCapacity(t, db, 1, 20)
}
