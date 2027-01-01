// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
)

// The assignment row is also the serialization point for a room. No process
// cache or sticky connection is authoritative. NULL is a host-ended room.
const ClusterStateSchema = `
CREATE TABLE IF NOT EXISTS dynamic_cluster_meeting_state (
 tenant_id TEXT NOT NULL, room_id TEXT NOT NULL, generation BIGINT NOT NULL CHECK(generation>0),
 revision BIGINT NOT NULL CHECK(revision>0), snapshot BYTEA, expires_at TIMESTAMPTZ NOT NULL,
 next_check TIMESTAMPTZ NOT NULL,
 PRIMARY KEY (tenant_id,room_id),
 FOREIGN KEY (tenant_id,room_id) REFERENCES dynamic_cluster_meetings(tenant_id,room_id)
);
CREATE INDEX IF NOT EXISTS dynamic_cluster_state_due ON dynamic_cluster_meeting_state(next_check);
`

type CommandRoute struct {
	Tenant, Room, Node, Incarnation string
	Generation                      int64
}

// ClusterRooms uses a bounded number of transactions. Leave connections for
// token verification, calendar reads and the directory heartbeat.
type ClusterRooms struct {
	service   *Service
	db        *sql.DB
	timeout   time.Duration
	exclusive bool
	limit     int
	slots     chan struct{}
	invite    func(context.Context, string, string) ([]string, error)
}

func (s *Service) ClusterRooms(db *sql.DB, timeout time.Duration, exclusive bool, tenantLimit int, invite func(context.Context, string, string) ([]string, error)) *ClusterRooms {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	parallel := 8
	if n := db.Stats().MaxOpenConnections; n > 0 {
		parallel = max(1, min(parallel, n/3))
	}
	return &ClusterRooms{service: s, db: db, timeout: timeout, exclusive: exclusive, limit: tenantLimit, slots: make(chan struct{}, parallel), invite: invite}
}

func (s *Service) isolated(ctx context.Context) *Service {
	one := &Service{rooms: make(map[string]*meetingRoom), ctx: ctx, http: s.http, turnSecret: s.turnSecret, turnURLs: s.turnURLs, roomCapacity: s.roomCapacity, nodesPerRoom: s.nodesPerRoom, recordingEnabled: s.recordingEnabled, autoRecord: s.autoRecord}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.nodes {
		// An unsuccessful negotiation should also steer the next room away
		// from this origin. Share only the backoff, never room-local counters.
		one.nodes = append(one.nodes, &mediaNode{client: n.client, capacity: n.capacity, unavailableUntil: n.unavailableUntil,
			onUnavailable: func(until time.Time) {
				s.mu.Lock()
				defer s.mu.Unlock()
				if until.After(n.unavailableUntil) {
					n.unavailableUntil = until
				}
			},
		})
	}
	return one
}

// Ban maps a visible participant session to its authenticated identity.
// Clients never supply arbitrary user IDs or a tenant in the request body.
func (s *Service) Ban(owner Account, id, session string, block bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.room(owner, id)
	if r == nil || owner.GuestInvite != "" || r.owner != owner.UserID || s.beforeJoin == nil {
		return ErrNotFound
	}
	for user, old := range r.banned {
		if old == session {
			if !block {
				delete(r.banned, user)
			}
			return nil
		}
	}
	if !block {
		return nil
	}
	p := r.members[session]
	if p == nil || p.user == r.owner || !time.Now().Before(p.expires) {
		return ErrNotFound
	}
	if len(r.banned) >= 1024 {
		return ErrLimit
	}
	if r.banned == nil {
		r.banned = make(map[string]string)
	}
	r.banned[p.user] = session
	s.detach(r, p, time.Now())
	if p.ready {
		s.afterCommit = append(s.afterCommit, func() { s.release(id, p) })
	}
	return nil
}

// End is only available to the authenticated room owner on the durable path.
// Keep a tombstone until the original expiry so stale requests cannot reopen it.
func (s *Service) End(owner Account, id string) error {
	s.mu.Lock()
	r := s.room(owner, id)
	if r == nil || owner.GuestInvite != "" || r.owner != owner.UserID || s.beforeJoin == nil {
		s.mu.Unlock()
		return ErrNotFound
	}
	var peers []*member
	for _, p := range r.members {
		if p.ready {
			peers = append(peers, p)
		}
		s.detach(r, p, time.Now())
	}
	s.ended = true
	delete(s.rooms, id)
	s.mu.Unlock()
	for _, p := range peers {
		s.afterCommit = append(s.afterCommit, func() { s.release(id, p) })
	}
	return nil
}

func (c *ClusterRooms) checkGuests(ctx context.Context, s *Service, r *meetingRoom) error {
	hashes := map[string]bool{}
	for _, m := range r.members {
		if m.guestInvite != "" {
			hashes[m.guestInvite] = true
		}
	}
	for _, entry := range r.lobby {
		hashes[entry.invite] = true
	}
	if len(hashes) == 0 {
		return nil
	}
	if c.invite == nil {
		return ErrUnavailable
	}
	current, err := c.invite(ctx, r.tenant, r.id)
	if err != nil {
		return err
	}
	for _, hash := range current {
		delete(hashes, hash)
	}
	for hash := range hashes {
		s.RevokeGuests(r.tenant, r.id, hash)
	}
	return nil
}

func nextRoomCheck(r *meetingRoom, now time.Time) time.Time {
	next := r.expires
	sooner := func(t time.Time) {
		if t.Before(next) {
			next = t
		}
	}
	if len(r.members) == 0 && len(r.lobby) == 0 {
		sooner(r.emptySince.Add(roomIdle))
	}
	if len(r.lobby) > 0 {
		sooner(now.Add(5 * time.Second))
	}
	for _, pending := range r.restores {
		sooner(time.UnixMilli(pending.RetryMS))
	}
	for _, m := range r.members {
		sooner(m.expires)
		if m.guestInvite != "" {
			sooner(now.Add(5 * time.Second))
		}
	}
	return next
}

const claimSQL = `SELECT m.owner_id FROM dynamic_cluster_meetings m
 JOIN dynamic_cluster_nodes n ON n.node_id=m.node_id AND n.incarnation=m.incarnation
 JOIN dynamic_cluster_coordinators c ON c.node_id=m.node_id AND c.incarnation=m.incarnation
 WHERE m.tenant_id=$1 AND m.room_id=$2 AND m.node_id=$3 AND m.incarnation=$4 AND m.generation=$5
 AND NOT m.released AND n.state IN ('ready','draining') AND n.heartbeat>clock_timestamp()-$6::interval`

func (c *ClusterRooms) Run(ctx context.Context, route CommandRoute, joinKey string, do func(*Service)) error {
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return ctx.Err()
	case <-c.service.ctx.Done():
		return ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 16*time.Second)
	defer cancel()
	stop := context.AfterFunc(c.service.ctx, cancel)
	defer stop()
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	args := []any{route.Tenant, route.Room, route.Node, route.Incarnation, route.Generation, c.timeout.String()}
	var owner string
	// Read the snapshot in a separate statement AFTER locking. A waiter at
	// READ COMMITTED must see the preceding command's newly committed state.
	if err = tx.QueryRowContext(ctx, claimSQL+" FOR UPDATE OF m", args...).Scan(&owner); err != nil {
		return fmt.Errorf("meeting claim: %w", err)
	}
	var raw []byte
	var expires time.Time
	var generation int64
	err = tx.QueryRowContext(ctx, `SELECT snapshot,expires_at,generation FROM dynamic_cluster_meeting_state
 WHERE tenant_id=$1 AND room_id=$2`, route.Tenant, route.Room).Scan(&raw, &expires, &generation)
	found := err == nil
	if !found && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	now := time.Now()
	if found && generation > route.Generation {
		return ErrUnavailable
	}
	if found && raw == nil && expires.After(now) {
		return ErrNotFound
	}
	one := c.service.isolated(ctx)
	for _, n := range one.nodes {
		n.client.Generation = route.Generation
		n.client.Incarnation = route.Incarnation
	}
	var prepareErr error
	one.beforeJoin = func(web bool) error {
		prepareErr = one.prepareClusterCapacity(ctx, tx, route.Tenant, route.Room, c.exclusive && web, c.limit)
		return prepareErr
	}
	if joinKey != "" {
		digest := sha256.Sum256([]byte(joinKey))
		one.joinKey = hex.EncodeToString(digest[:])
	}
	var webinar bool
	if len(raw) > 0 && now.Before(expires) {
		r, e := one.decodeClusterRoom(raw, route.Tenant, route.Room, owner)
		if e != nil {
			return e
		}
		webinar = r.webinar
		one.rooms[r.id] = r
		// Expired leases must be reclaimable even when the previous SFU
		// has disappeared. Only surviving bindings need an acknowledgement.
		one.reap(now, false)
		// Complete the handover at every assigned SFU before publishing the
		// new snapshot generation or acting on behalf of the new owner.
		if generation != route.Generation {
			if err = one.advanceMedia(ctx, r); err != nil {
				return fmt.Errorf("meeting media handover: %w", err)
			}
			one.reap(time.Now(), false)
		}
		if r = one.rooms[route.Room]; r != nil {
			if err = c.checkGuests(ctx, one, r); err != nil {
				return err
			}
		}
	}
	if do != nil {
		do(one)
	}
	if prepareErr != nil {
		return prepareErr
	}
	if one.mediaErr != nil {
		return one.mediaErr
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	r := one.rooms[route.Room]
	var next []byte
	var check time.Time
	if r != nil {
		if r.owner != owner || r.tenant != route.Tenant || r.id != route.Room {
			return ErrNotFound
		}
		// Commit the intent and retry deadline before allowing a standby to
		// publish anything. A new coordinator can retry with its own fence.
		one.scheduleRestores(c.service.ctx, r, time.Now(), generation != route.Generation, func(part restorePart) {
			// Failure here leaves the intent in the snapshot for a safe retry.
			_ = c.Run(c.service.ctx, route, "", func(current *Service) {
				if room := current.rooms[route.Room]; room != nil {
					room.ackRestore(part)
				}
			})
		})
		next, err = encodeClusterRoom(r)
		if err != nil {
			return err
		}
		webinar, expires, check = r.webinar, r.expires, nextRoomCheck(r, time.Now())
	}
	changed := !bytes.Equal(next, raw) || found && generation != route.Generation || one.ended
	if changed || found && r == nil {
		if err = one.saveClusterCapacity(ctx, tx, route.Tenant, route.Room, c.exclusive && webinar, c.limit); err != nil {
			return err
		}
		if r == nil && !one.ended {
			_, err = tx.ExecContext(ctx, "DELETE FROM dynamic_cluster_meeting_state WHERE tenant_id=$1 AND room_id=$2", route.Tenant, route.Room)
		} else {
			if one.ended {
				check = expires
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO dynamic_cluster_meeting_state AS s
 (tenant_id,room_id,generation,revision,snapshot,expires_at,next_check) VALUES($1,$2,$3,1,$4,$5,$6)
 ON CONFLICT(tenant_id,room_id) DO UPDATE SET generation=EXCLUDED.generation,revision=s.revision+1,
 snapshot=EXCLUDED.snapshot,expires_at=EXCLUDED.expires_at,next_check=EXCLUDED.next_check`, route.Tenant, route.Room, route.Generation, next, expires, check)
		}
		if err != nil {
			return err
		}
	} else if do == nil && r != nil {
		if _, err = tx.ExecContext(ctx, `UPDATE dynamic_cluster_meeting_state SET next_check=$3 WHERE tenant_id=$1 AND room_id=$2`, route.Tenant, route.Room, check); err != nil {
			return err
		}
	}
	// No success may escape after an intervening fence. Lock the node only
	// across commit, not across the network call to the media server.
	if err = tx.QueryRowContext(ctx, claimSQL+" FOR SHARE OF n", args...).Scan(&owner); err != nil {
		return fmt.Errorf("meeting commit: %w", err)
	}
	if one.ended {
		if _, err = tx.ExecContext(ctx, "UPDATE dynamic_cluster_meetings SET released=true WHERE tenant_id=$1 AND room_id=$2", route.Tenant, route.Room); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for _, cleanup := range one.afterCommit {
		go cleanup()
	}
	return nil
}

// Each origin acknowledges the same generation. A partial advance can be
// retried, but is never rolled back, even if the snapshot commit fails.
func (s *Service) advanceMedia(ctx context.Context, r *meetingRoom) error {
	if len(r.members) == 0 {
		return nil
	}
	nodes := map[*mediaNode]bool{r.stage: true}
	for _, shard := range r.shards {
		nodes[shard] = true
	}
	for _, p := range r.members {
		nodes[p.node] = true
	}
	failed, err := claimMediaNodes(ctx, r.id, nodes)
	if err == nil || failed == nil || !errors.Is(err, meetingmedia.ErrUnavailable) || ctx.Err() != nil {
		return err
	}
	// A fenced coordinator may also have lost its media node. Never
	// bypass a stale or unacknowledged generation on a reachable SFU.
	if spare := probeReplacements(ctx, s.nodes, failed); spare != nil {
		return s.relocate(ctx, r, failed, spare)
	}
	return err
}

// Sweep adopts transferred rooms before the next browser poll. It also
// handles lease expiry and revoked guest links even in quiet rooms.
func (c *ClusterRooms) Sweep(ctx context.Context, node, incarnation string) error {
	rows, err := c.db.QueryContext(ctx, `SELECT m.tenant_id,m.room_id,m.generation FROM dynamic_cluster_meetings m
 JOIN dynamic_cluster_meeting_state s USING (tenant_id,room_id)
 WHERE m.node_id=$1 AND m.incarnation=$2 AND NOT m.released
 AND (s.generation<m.generation OR s.next_check<=clock_timestamp())
 ORDER BY (s.generation<m.generation) DESC,s.next_check LIMIT 1024`, node, incarnation)
	if err != nil {
		return err
	}
	var batch []CommandRoute
	for rows.Next() {
		route := CommandRoute{Node: node, Incarnation: incarnation}
		if err = rows.Scan(&route.Tenant, &route.Room, &route.Generation); err != nil {
			rows.Close()
			return err
		}
		batch = append(batch, route)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	var group sync.WaitGroup
	var once sync.Once
	var first error
	jobs := make(chan CommandRoute, len(batch))
	for _, r := range batch {
		jobs <- r
	}
	close(jobs)
	for range min(len(batch), 4, cap(c.slots)) {
		group.Go(func() {
			for route := range jobs {
				if ctx.Err() != nil {
					return
				}
				if e := c.Run(ctx, route, "", nil); e != nil {
					once.Do(func() { first = e })
				}
			}
		})
	}
	group.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return first
}
