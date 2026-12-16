// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
)

// MediaInspection is safe to show in the operator CLI. Session identifiers,
// guest credentials, names and the raw snapshot never leave this package.
type MediaInspection struct {
	Generation int64              `json:"generation"`
	Revision   int64              `json:"revision"`
	Status     string             `json:"status"`
	Nodes      []MediaObservation `json:"nodes"`
}

type MediaObservation struct {
	Origin     string `json:"origin"`
	Status     string `json:"status"`
	Expected   int    `json:"expected_ready"`
	Reserved   int    `json:"pending_sdp"`
	Matched    int    `json:"matched"`
	Missing    int    `json:"missing"`
	Unexpected int    `json:"unexpected"`
	Mismatched int    `json:"mismatched"`
}

// Only active leases with completed SDP require a ready peer. A reservation
// alone is not evidence that any connection was ever opened.
func compareInventory(o *MediaObservation, expected map[string]*member, inv meetingmedia.Inventory) {
	seen := make(map[string]bool, len(inv.Peers))
	for _, peer := range inv.Peers {
		p := expected[peer.ID]
		seen[peer.ID] = true
		switch {
		case p == nil:
			o.Unexpected++
		case p.slot != peer.Slot || p.ready != peer.Ready:
			o.Mismatched++
		case p.ready:
			o.Matched++
		}
	}
	for id, p := range expected {
		if p.ready && !seen[id] {
			o.Missing++
		}
	}
	o.Status = "ok"
	if o.Missing+o.Unexpected+o.Mismatched > 0 {
		o.Status = "diverged"
	}
}

func inspectOrigin(ctx context.Context, c meetingmedia.Client, room string, expected map[string]*member) MediaObservation {
	o := MediaObservation{Origin: c.Origin, Status: "unavailable"}
	for _, p := range expected {
		if p.ready {
			o.Expected++
		} else {
			o.Reserved++
		}
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	h, err := c.Health(probe)
	if err != nil || !h.Ready {
		return o
	}
	if !h.GenerationInventory {
		o.Status = "unsupported"
		return o
	}
	inv, err := c.Inventory(probe, room)
	if errors.Is(err, meetingmedia.ErrGeneration) {
		o.Status = "generation_unconfirmed"
		// Before the first offer a reserved SFU need not have seen this room.
		if o.Expected == 0 {
			o.Status = "unconfirmed_without_ready_peers"
		}
		return o
	}
	if err != nil {
		return o
	}
	compareInventory(&o, expected, inv)
	return o
}

const inspectAssignment = ` FROM dynamic_cluster_meetings m
 JOIN dynamic_cluster_meeting_state s USING (tenant_id,room_id)
 WHERE m.tenant_id=$1 AND m.room_id=$2 AND NOT m.released AND s.snapshot IS NOT NULL AND s.expires_at>clock_timestamp()`

// InspectMedia is a read-only point-in-time comparison. No SQL locks or
// reservations are held across network requests. Recheck the version before
// reporting a discrepancy, as an active room can change during the probes.
func (s *Service) InspectMedia(ctx context.Context, db *sql.DB, tenant, room string) (MediaInspection, error) {
	var result MediaInspection
	if tenant == "" || !validSnapshotID(room) || db == nil {
		return result, ErrInvalid
	}
	var owner, boot string
	var generation int64
	var wire []byte
	err := db.QueryRowContext(ctx, `SELECT m.owner_id,m.incarnation,m.generation,s.generation,s.revision,s.snapshot`+inspectAssignment, tenant, room).Scan(&owner, &boot, &result.Generation, &generation, &result.Revision, &wire)
	if errors.Is(err, sql.ErrNoRows) {
		return result, ErrNotFound
	}
	if err != nil {
		return result, err
	}
	if generation != result.Generation {
		result.Status = "handover_pending"
		return result, nil
	}
	// Reserve time for the final SQL check even when every SFU is slow.
	probeCtx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	one := s.isolated(ctx)
	r, err := one.decodeClusterRoom(wire, tenant, room, owner)
	if err != nil {
		return result, err
	}
	now := time.Now()
	byNode := map[*mediaNode]map[string]*member{}
	var firstExpiry time.Time
	for id, p := range r.members {
		if !p.expires.After(now) {
			continue
		}
		if firstExpiry.IsZero() || p.expires.Before(firstExpiry) {
			firstExpiry = p.expires
		}
		if byNode[p.node] == nil {
			byNode[p.node] = map[string]*member{}
		}
		byNode[p.node][id] = p
	}
	if len(byNode) > 0 && byNode[r.stage] == nil {
		byNode[r.stage] = map[string]*member{}
	}
	if len(byNode) > 0 {
		for _, n := range r.shards {
			if byNode[n] == nil {
				byNode[n] = map[string]*member{}
			}
		}
	}
	result.Nodes = make([]MediaObservation, len(byNode))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	i := 0
	for n, peers := range byNode {
		index := i
		i++
		client := n.client
		client.Generation, client.Incarnation = generation, boot
		sem <- struct{}{}
		wg.Go(func() { defer func() { <-sem }(); result.Nodes[index] = inspectOrigin(probeCtx, client, room, peers) })
	}
	wg.Wait()
	// A writer can have changed the SFU without committing a new snapshot
	// yet. Skip a busy assignment rather than reporting false divergence.
	var unchanged bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1`+inspectAssignment+`
 AND m.incarnation=$3 AND m.generation=$4 AND s.generation=$4 AND s.revision=$5
 FOR SHARE OF m,s SKIP LOCKED)`, tenant, room, boot, generation, result.Revision).Scan(&unchanged)
	if err != nil {
		return MediaInspection{}, err
	}
	if !unchanged || !firstExpiry.IsZero() && !time.Now().Before(firstExpiry) {
		result.Nodes = nil
		result.Status = "changed_during_probe"
		return result, nil
	}
	slices.SortFunc(result.Nodes, func(a, b MediaObservation) int { return strings.Compare(a.Origin, b.Origin) })
	result.Status = "ok"
	if len(result.Nodes) == 0 {
		result.Status = "no_active_leases"
	}
	for _, node := range result.Nodes {
		switch node.Status {
		case "ok":
		case "diverged":
			result.Status = "diverged"
		default:
			if result.Status == "ok" {
				result.Status = "unconfirmed"
			}
		}
	}
	return result, nil
}
