// SPDX-License-Identifier: Apache-2.0
package cluster

import (
	"context"
	"database/sql"
	"errors"

	"github.com/lib/pq"
)

// Remaining includes rooms skipped because of an in-flight command, a quota
// or insufficient capacity. An expired heartbeat alone never qualifies.
type MeetingRecoveryReport struct {
	Transferred int `json:"transferred"`
	Remaining   int `json:"remaining"`
}

// Only the exact old boot may authorize a move. A replacement using its node
// name cannot inherit the assignment or authorize a drain on the old boot.
// A second transfer can precede the first command on the intermediate owner.
const recoverableMeetings = `
 FROM dynamic_cluster_meetings m
 JOIN dynamic_cluster_meeting_state s USING(tenant_id,room_id)
 LEFT JOIN dynamic_cluster_nodes src ON src.node_id=m.node_id AND src.incarnation=m.incarnation
 LEFT JOIN dynamic_cluster_coordinators pool ON pool.node_id=m.node_id AND pool.incarnation=m.incarnation
 CROSS JOIN LATERAL (SELECT EXISTS(SELECT 1 FROM dynamic_cluster_fences f
     WHERE f.node_id=m.node_id AND f.incarnation=m.incarnation) AS fenced) proof
 WHERE NOT m.released AND s.snapshot IS NOT NULL AND s.expires_at>clock_timestamp() AND s.generation<=m.generation
 AND (proof.fenced OR (pool.node_id IS NOT NULL AND src.state='draining'
                       AND src.heartbeat>clock_timestamp()-$1::interval))`

// A fenced owner's slots may have been used for new rooms in the meantime.
// A planned drain already consumes one of the organizer's four slots.
const meetingOwnerAvailable = `
 AND (SELECT count(*) FROM dynamic_cluster_meetings a
      WHERE a.tenant_id=m.tenant_id AND a.owner_id=m.owner_id AND a.room_id<>m.room_id AND NOT a.released
      AND NOT EXISTS(SELECT 1 FROM dynamic_cluster_fences f
                     WHERE f.node_id=a.node_id AND f.incarnation=a.incarnation))<4`

type meetingDestination struct {
	id, boot, site  string
	count, capacity int
	tenants         map[string]int
}

// d.begin also serializes ResolveMeeting, registering a coordinator and
// changing node state. Concurrent idle collection can only reduce these counts.
func meetingDestinations(ctx context.Context, tx *sql.Tx, timeout string) ([]meetingDestination, error) {
	rows, err := tx.QueryContext(ctx, `
 SELECT n.node_id,n.incarnation,c.site,c.room_limit,coalesce(m.tenant_id,''),count(m.room_id)
 FROM dynamic_cluster_nodes n JOIN dynamic_cluster_coordinators c USING(node_id,incarnation)
 LEFT JOIN dynamic_cluster_meetings m ON m.node_id=n.node_id AND m.incarnation=n.incarnation AND NOT m.released
 WHERE n.state='ready' AND n.heartbeat>clock_timestamp()-$1::interval
 AND NOT EXISTS(SELECT 1 FROM dynamic_cluster_fences f WHERE f.node_id=n.node_id AND f.incarnation=n.incarnation)
 GROUP BY n.node_id,c.node_id,m.tenant_id ORDER BY n.node_id`, timeout)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var nodes []meetingDestination
	for rows.Next() {
		var n meetingDestination
		var tenant string
		var count int
		if err = rows.Scan(&n.id, &n.boot, &n.site, &n.capacity, &tenant, &count); err != nil {
			return nil, err
		}
		if len(nodes) == 0 || nodes[len(nodes)-1].id != n.id {
			n.tenants = make(map[string]int)
			nodes = append(nodes, n)
		}
		dst := &nodes[len(nodes)-1]
		dst.count += count
		dst.tenants[tenant] = count
	}
	return nodes, rows.Err()
}

func bestMeetingDestination(nodes []meetingDestination, tenant, site string) *meetingDestination {
	var best *meetingDestination
	for i := range nodes {
		n := &nodes[i]
		if n.count >= n.capacity || n.tenants[tenant] >= 256 {
			continue
		}
		// Same order as ResolveMeeting: load fraction, site, stable node ID.
		if best == nil || n.count*best.capacity < best.count*n.capacity ||
			(n.count*best.capacity == best.count*n.capacity && n.site == site && best.site != site) {
			best = n
		}
	}
	return best
}

// ReassignMeetings moves the directory pointer only. A command holds its
// assignment FOR UPDATE through commit, so SKIP LOCKED is a per-room barrier.
// The new coordinator adopts the older snapshot and existing SFU reservations.
func (d *Directory) ReassignMeetings(ctx context.Context, limit int) (MeetingRecoveryReport, error) {
	var zero MeetingRecoveryReport
	if d == nil || d.DB == nil {
		return zero, ErrUnavailable
	}
	if limit < 1 || limit > 1000 {
		return zero, errors.New("cluster: meeting reassignment batch must be 1..1000")
	}
	// Most worker ticks are idle. Avoid contending with normal placement
	// and mailbox recovery on the directory lock unless there is work.
	timeout := d.timeout().String()
	var pending bool
	if err := d.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1`+recoverableMeetings+`)`, timeout).Scan(&pending); err != nil || !pending {
		return zero, err
	}
	tx, err := d.begin(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	nodes, err := meetingDestinations(ctx, tx, timeout)
	if err != nil {
		return zero, err
	}

	// Filter permanently blocked tenants before LIMIT. Otherwise a single
	// tenant at quota can starve all later rooms on every worker tick.
	full := map[string]int{}
	free := 0
	for _, n := range nodes {
		if n.count >= n.capacity {
			continue
		}
		free++
		for tenant, count := range n.tenants {
			if count >= 256 {
				full[tenant]++
			}
		}
	}
	blocked := []string{}
	for tenant, count := range full {
		if count == free {
			blocked = append(blocked, tenant)
		}
	}
	if free == 0 {
		limit = 0
	}
	rows, err := tx.QueryContext(ctx, `
 SELECT m.tenant_id,m.room_id,coalesce(pool.site,'')`+recoverableMeetings+meetingOwnerAvailable+`
 AND NOT(m.tenant_id=ANY($2::text[]))
 ORDER BY proof.fenced DESC,m.assigned_at,m.tenant_id,m.room_id LIMIT $3 FOR UPDATE OF m SKIP LOCKED`,
		timeout, pq.Array(blocked), limit)
	if err != nil {
		return zero, err
	}
	type candidate struct{ tenant, room, site string }
	var batch []candidate
	for rows.Next() {
		var item candidate
		if err = rows.Scan(&item.tenant, &item.room, &item.site); err != nil {
			rows.Close()
			return zero, err
		}
		batch = append(batch, item)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return zero, err
	}

	var report MeetingRecoveryReport
	for _, item := range batch {
		dst := bestMeetingDestination(nodes, item.tenant, item.site)
		if dst == nil {
			continue
		}
		// Check the snapshot in a fresh READ COMMITTED statement under the
		// assignment lock. Earlier moves in this batch also count toward the
		// organizer limit. Neither side may time out during a planned drain.
		res, err := tx.ExecContext(ctx, `
 UPDATE dynamic_cluster_meetings SET node_id=$4,incarnation=$5,generation=generation+1,assigned_at=clock_timestamp()
 WHERE tenant_id=$2 AND room_id=$3
 AND EXISTS(SELECT 1`+recoverableMeetings+meetingOwnerAvailable+` AND m.tenant_id=$2 AND m.room_id=$3)
 AND EXISTS(SELECT 1 FROM dynamic_cluster_nodes n JOIN dynamic_cluster_coordinators c USING(node_id,incarnation)
            WHERE n.node_id=$4 AND n.incarnation=$5 AND n.state='ready'
            AND n.heartbeat>clock_timestamp()-$1::interval)`, timeout, item.tenant, item.room, dst.id, dst.boot)
		if err != nil {
			return zero, err
		}
		changed, err := res.RowsAffected()
		if err != nil {
			return zero, err
		}
		if changed == 1 {
			dst.count++
			dst.tenants[item.tenant]++
			report.Transferred++
		}
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*)`+recoverableMeetings, timeout).Scan(&report.Remaining); err != nil {
		return zero, err
	}
	if err = tx.Commit(); err != nil {
		return zero, err
	}
	return report, nil
}
