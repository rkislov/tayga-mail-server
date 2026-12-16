// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"context"
	"database/sql"
	"encoding/json"
	"hash/crc32"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"
)

// ClusterCapacitySchema is installed by cluster init. Admission and the
// coordinator snapshot commit together on the directory database.
const ClusterCapacitySchema = `
CREATE TABLE IF NOT EXISTS dynamic_cluster_sfu_nodes (
 origin TEXT PRIMARY KEY,
 observed_capacity INTEGER,
 extra_peers INTEGER NOT NULL DEFAULT 0 CHECK(extra_peers>=0),
 observed_at TIMESTAMPTZ
);
CREATE TABLE IF NOT EXISTS dynamic_cluster_sfu_reservations (
 tenant_id TEXT NOT NULL, room_id TEXT NOT NULL, origin TEXT NOT NULL REFERENCES dynamic_cluster_sfu_nodes(origin),
 session_id TEXT NOT NULL, slots INTEGER NOT NULL CHECK(slots>0),
 node_limit INTEGER NOT NULL CHECK(node_limit>0), ready INTEGER NOT NULL CHECK(ready BETWEEN 0 AND slots),
 exclusive BOOLEAN NOT NULL, expires_at TIMESTAMPTZ NOT NULL, release_after TIMESTAMPTZ,
 PRIMARY KEY (tenant_id,room_id,origin,session_id)
);
ALTER TABLE dynamic_cluster_sfu_reservations ADD COLUMN IF NOT EXISTS release_after TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS dynamic_cluster_sfu_origin_expiry ON dynamic_cluster_sfu_reservations(origin,expires_at);
CREATE INDEX IF NOT EXISTS dynamic_cluster_sfu_expiry ON dynamic_cluster_sfu_reservations(expires_at);`

// The coordinator lease lasts 30s. The SFU keeps a negotiated peer for 45s
// and sweeps every 5s. Do not spend its seat on another room during that gap.
const clusterMediaGrace = 25 * time.Second

func mediaOrigin(n *mediaNode) string {
	return strings.TrimSuffix(strings.ToLower(n.client.Origin), ":443")
}

type clusterLoad struct {
	slots, mine, limit, extra int
	exclusive                 bool
}

// Capacity comes from the smallest active configured limit and fresh SFU
// observations. A failed probe never erases a reservation.
func clusterLoads(ctx context.Context, tx *sql.Tx, tenant, room string, origins []string) (map[string]clusterLoad, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT n.origin,coalesce(sum(r.slots),0),
       coalesce(sum(r.slots) FILTER(WHERE r.tenant_id=$1 AND r.room_id=$2),0),
       least(coalesce(min(r.node_limit),2147483647),
             CASE WHEN n.observed_at>statement_timestamp()-interval '30 seconds' THEN n.observed_capacity END),
       CASE WHEN n.observed_at>statement_timestamp()-interval '30 seconds' THEN n.extra_peers ELSE 0 END,
       coalesce(bool_or(r.exclusive),false)
FROM dynamic_cluster_sfu_nodes n
LEFT JOIN dynamic_cluster_sfu_reservations r ON n.origin=r.origin AND r.expires_at>statement_timestamp()
WHERE n.origin=ANY($3::text[])
GROUP BY n.origin`, tenant, room, pq.Array(origins))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]clusterLoad, len(origins))
	for rows.Next() {
		var key string
		var load clusterLoad
		if err := rows.Scan(&key, &load.slots, &load.mine, &load.limit, &load.extra, &load.exclusive); err != nil {
			return nil, err
		}
		out[key] = load
	}
	return out, rows.Err()
}

func (l clusterLoad) blocked(exclusive bool) bool {
	return (l.exclusive || exclusive) && (l.slots > l.mine || l.extra > 0)
}

// Prepare only the disposable, per-command service. This read is optimistic:
// no pool locks across an HTTP handler. saveClusterCapacity rechecks after
// acquiring just the affected SFUs. Local counters already include this room.
func (s *Service) prepareClusterCapacity(ctx context.Context, tx *sql.Tx, tenant, room string, exclusive bool, tenantLimit int) error {
	if len(s.nodes) == 0 || tenantLimit < 0 {
		return ErrUnavailable
	}
	origins := make([]string, 0, len(s.nodes))
	for _, n := range s.nodes {
		key := mediaOrigin(n)
		if key == "" || slices.Contains(origins, key) {
			return ErrUnavailable
		}
		origins = append(origins, key)
	}
	loads, err := clusterLoads(ctx, tx, tenant, room, origins)
	if err != nil {
		return err
	}
	// Spread equal-cost first choices among coordinators in a burst.
	i := int(crc32.ChecksumIEEE([]byte(room)) % uint32(len(s.nodes)))
	s.nodes = append(s.nodes[i:len(s.nodes):len(s.nodes)], s.nodes[:i]...)
	dedicatedFree := false
	for _, n := range s.nodes {
		l, ok := loads[mediaOrigin(n)]
		if !ok {
			continue
		}
		n.used = max(n.used, l.slots-n.reserved) + l.extra + max(0, n.capacity-l.limit)
		if l.blocked(exclusive) {
			n.used = n.capacity
		}
		if l.mine > 0 && n.used+n.reserved < n.capacity && !time.Now().Before(n.unavailableUntil) {
			dedicatedFree = true
		}
	}
	// An exclusive webinar fills its existing SFU before taking another.
	if r := s.rooms[room]; exclusive && !s.relocating && dedicatedFree && r != nil && r.reserved {
		for _, n := range s.nodes {
			if loads[mediaOrigin(n)].mine == 0 {
				n.used = n.capacity
			}
		}
	}
	return nil
}

// An empty session_id is the room-wide stage. Audience reservations are
// keyed by the actual session. One speaker leaving must not free the stage.
type clusterReservation struct {
	Origin  string    `json:"origin"`
	Session string    `json:"session_id"`
	Slots   int       `json:"slots"`
	Limit   int       `json:"node_limit"`
	Ready   int       `json:"ready"`
	Expires time.Time `json:"expires_at"`
}

func (s *Service) clusterReservations(tenant, room string) ([]clusterReservation, []string, error) {
	r := s.rooms[room]
	if r == nil {
		return nil, nil, nil
	}
	if r.tenant != tenant || r.id != room {
		return nil, nil, ErrNotFound
	}
	if len(r.members) == 0 {
		return nil, nil, nil
	}
	if !r.reserved || r.stage == nil {
		return nil, nil, ErrUnavailable
	}
	if len(r.shards) > 0 {
		return r.shardReservations()
	}
	main := clusterReservation{Origin: mediaOrigin(r.stage), Slots: r.stageSize(), Limit: r.stage.capacity}
	origins := []string{main.Origin}
	var claims []clusterReservation
	for _, p := range r.members {
		if p.node == nil || p.id == "" {
			return nil, nil, ErrUnavailable
		}
		expiry := p.expires
		ready := 0
		if p.ready {
			expiry = expiry.Add(clusterMediaGrace)
			ready = 1
		}
		if expiry.After(main.Expires) {
			main.Expires = expiry
		}
		if p.slot >= 0 {
			if p.node != r.stage {
				return nil, nil, ErrUnavailable
			}
			main.Ready += ready
			continue
		}
		origin := mediaOrigin(p.node)
		if !slices.Contains(origins, origin) {
			origins = append(origins, origin)
		}
		claims = append(claims, clusterReservation{Origin: origin, Session: p.id, Slots: 1, Limit: p.node.capacity, Ready: ready, Expires: expiry})
	}
	return append(claims, main), origins, nil
}

// The caller holds the assignment row FOR UPDATE. Upsert a complete projection
// and compare it to the statement's old snapshot to detect new allocations.
// Lost DELETE responses cannot safely free ready peers immediately. Missing
// ready rows stay charged until their original media lease runs out.
const replaceClusterReservations = `
WITH wanted AS (
 SELECT * FROM jsonb_to_recordset($3::jsonb) AS w(
   origin text,session_id text,slots integer,node_limit integer,ready integer,expires_at timestamptz)
), removed AS (
 DELETE FROM dynamic_cluster_sfu_reservations r
 WHERE r.tenant_id=$1 AND r.room_id=$2
   AND (r.expires_at<=statement_timestamp() OR (r.ready=0 AND coalesce(r.release_after<=statement_timestamp(),true)))
   AND NOT EXISTS (SELECT 1 FROM wanted w WHERE w.origin=r.origin AND w.session_id=r.session_id)
), saved AS (
 INSERT INTO dynamic_cluster_sfu_reservations AS r
  (tenant_id,room_id,origin,session_id,slots,node_limit,ready,expires_at,exclusive,release_after)
 SELECT $1,$2,w.origin,w.session_id,w.slots,w.node_limit,w.ready,w.expires_at,$4,
        CASE WHEN w.ready>0 THEN w.expires_at END FROM wanted w
 ON CONFLICT(tenant_id,room_id,origin,session_id) DO UPDATE SET
   slots=EXCLUDED.slots,node_limit=EXCLUDED.node_limit,ready=EXCLUDED.ready,
   expires_at=greatest(r.release_after,EXCLUDED.expires_at),
   release_after=greatest(r.release_after,EXCLUDED.release_after),
   exclusive=EXCLUDED.exclusive
 WHERE (r.slots,r.node_limit,r.ready,r.expires_at,r.exclusive)
     IS DISTINCT FROM (EXCLUDED.slots,EXCLUDED.node_limit,EXCLUDED.ready,EXCLUDED.expires_at,EXCLUDED.exclusive)
)
SELECT EXISTS (
 SELECT 1 FROM wanted w LEFT JOIN dynamic_cluster_sfu_reservations r
 ON r.tenant_id=$1 AND r.room_id=$2 AND r.origin=w.origin AND r.session_id=w.session_id
 WHERE r.session_id IS NULL OR r.expires_at<=statement_timestamp() OR w.slots>r.slots OR r.exclusive<>$4
)`

// All errors require rolling back the enclosing READ COMMITTED transaction,
// including ErrLimit. A check uses a fresh snapshot after locking, so a waiter
// sees the previous winner. Renewals still work after an SFU is downscaled.
func (s *Service) saveClusterCapacity(ctx context.Context, tx *sql.Tx, tenant, room string, exclusive bool, tenantLimit int) error {
	if tenant == "" || room == "" || tenantLimit < 0 {
		return ErrUnavailable
	}
	claims, origins, err := s.clusterReservations(tenant, room)
	if err != nil {
		return err
	}
	if len(claims) == 0 {
		_, err = tx.ExecContext(ctx, `DELETE FROM dynamic_cluster_sfu_reservations
 WHERE tenant_id=$1 AND room_id=$2
 AND (expires_at<=statement_timestamp() OR (ready=0 AND coalesce(release_after<=statement_timestamp(),true)))`, tenant, room)
		return err
	}
	wire, err := json.Marshal(claims)
	if err != nil {
		return err
	}
	if tenantLimit > 0 {
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(1414353734,hashtext($1))`, tenant); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO dynamic_cluster_sfu_nodes(origin)
 SELECT unnest($1::text[]) ORDER BY 1 ON CONFLICT DO NOTHING`, pq.Array(origins)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `SELECT origin FROM dynamic_cluster_sfu_nodes
 WHERE origin=ANY($1::text[]) ORDER BY origin FOR UPDATE`, pq.Array(origins)); err != nil {
		return err
	}
	var grew bool
	if err = tx.QueryRowContext(ctx, replaceClusterReservations, tenant, room, string(wire), exclusive).Scan(&grew); err != nil || !grew {
		return err
	}
	if tenantLimit > 0 {
		var total int
		// A moved seat remains charged to its old SFU until lease expiry,
		// but the same room and session count only once against the tenant.
		if err = tx.QueryRowContext(ctx, `SELECT coalesce(sum(slots),0) FROM (
 SELECT max(slots) AS slots FROM dynamic_cluster_sfu_reservations
 WHERE tenant_id=$1 AND expires_at>statement_timestamp() GROUP BY room_id,session_id) AS seats`, tenant).Scan(&total); err != nil {
			return err
		}
		if total > tenantLimit {
			return ErrLimit
		}
	}
	loads, err := clusterLoads(ctx, tx, tenant, room, origins)
	if err != nil {
		return err
	}
	for _, key := range origins {
		l, ok := loads[key]
		if !ok || l.mine == 0 || l.slots+l.extra > l.limit || l.blocked(exclusive) {
			return ErrLimit
		}
	}
	return nil
}

// MonitorClusterCapacity runs once per coordinator, never per join. Network
// requests happen before any SQL lock. Only unmatched peers add pressure over
// the SQL allocation, since staged peers already occupy their stage slots.
func (s *Service) MonitorClusterCapacity(ctx context.Context, db *sql.DB) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		call, cancel := context.WithTimeout(ctx, 6*time.Second)
		err := s.reconcileClusterCapacity(call, db)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("meeting media capacity reconciliation failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) reconcileClusterCapacity(ctx context.Context, db *sql.DB) error {
	for _, status := range s.NodeStatuses(ctx) {
		h := status.Health
		if h == nil || h.Peers < 0 || h.Capacity < 0 {
			continue
		}
		limit := h.Capacity
		if !h.Ready {
			limit = 0
		}
		origin := strings.TrimSuffix(strings.ToLower(status.URL), ":443")
		if _, err := db.ExecContext(ctx, `
INSERT INTO dynamic_cluster_sfu_nodes(origin,observed_capacity,extra_peers,observed_at)
 SELECT $1,$2,greatest(0,$3::bigint-coalesce(sum(ready),0)),clock_timestamp()
 FROM dynamic_cluster_sfu_reservations WHERE origin=$1 AND expires_at>statement_timestamp()
 ON CONFLICT(origin) DO UPDATE SET observed_capacity=EXCLUDED.observed_capacity,
 extra_peers=EXCLUDED.extra_peers,observed_at=EXCLUDED.observed_at`, origin, limit, h.Peers); err != nil {
			return err
		}
	}
	_, err := db.ExecContext(ctx, `DELETE FROM dynamic_cluster_sfu_reservations WHERE ctid IN
 (SELECT ctid FROM dynamic_cluster_sfu_reservations WHERE expires_at<=statement_timestamp()
 ORDER BY expires_at LIMIT 4096 FOR UPDATE SKIP LOCKED)`)
	return err
}
