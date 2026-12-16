// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"slices"
	"strconv"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
)

// Interleave consecutive publisher slots. The ordered node list, not the
// current load or the order of the config, determines the mapping on restore.
func (r *meetingRoom) nodeForSlot(slot int) *mediaNode {
	if len(r.shards) == 0 || slot < 0 {
		return r.stage
	}
	return r.shards[slot%len(r.shards)]
}

func (r *meetingRoom) shardSize(index int) int {
	return (r.mediaSlots + len(r.shards) - 1 - index) / len(r.shards)
}

func (r *meetingRoom) nodeReservation(n *mediaNode) int {
	if !r.reserved {
		return 0
	}
	if i := slices.Index(r.shards, n); i >= 0 {
		return r.shardSize(i)
	}
	if len(r.shards) == 0 && n == r.stage {
		return r.stageSize()
	}
	return 0
}

func (s *Service) reserveShards(r *meetingRoom) error {
	r.shards = make([]*mediaNode, s.nodesPerRoom)
	now := time.Now()
	for i := range r.shards {
		var best *mediaNode
		for _, n := range s.nodes {
			load := n.used + n.reserved
			if load+r.shardSize(i) > n.capacity || now.Before(n.unavailableUntil) || slices.Contains(r.shards, n) {
				continue
			}
			if best == nil || load*best.capacity < (best.used+best.reserved)*n.capacity {
				best = n
			}
		}
		if best == nil {
			r.shards = nil
			return ErrLimit
		}
		r.shards[i] = best
	}
	for i, n := range r.shards {
		n.reserved += r.shardSize(i)
	}
	r.stage, r.reserved = r.shards[0], true
	return nil
}

func (r *meetingRoom) bridges(local *mediaNode) *meetingmedia.Bridges {
	if len(r.shards) == 0 {
		return nil
	}
	b := &meetingmedia.Bridges{StageSize: r.mediaSlots, BridgeOrigin: local.client.Origin}
	for _, n := range r.shards {
		if n != local {
			b.Bridges = append(b.Bridges, n.client.Origin)
		}
	}
	return b
}

func (r *meetingRoom) shardReservations() ([]clusterReservation, []string, error) {
	var expiry time.Time
	ready := make([]int, len(r.shards))
	for _, p := range r.members {
		if p.slot < 0 || p.node == nil || p.node != r.nodeForSlot(p.slot) {
			return nil, nil, ErrUnavailable
		}
		t := p.expires
		if p.ready {
			t = t.Add(clusterMediaGrace)
			ready[p.slot%len(ready)]++
		}
		if expiry.Before(t) {
			expiry = t
		}
	}
	var claims []clusterReservation
	var origins []string
	for i, n := range r.shards {
		// A stable logical id charges a relocated partition only once to the
		// tenant, while both physical nodes retain their independent grace leases.
		key := "shard-" + strconv.Itoa(i)
		origin := mediaOrigin(n)
		claims = append(claims, clusterReservation{Origin: origin, Session: key, Slots: r.shardSize(i), Limit: n.capacity, Ready: ready[i], Expires: expiry})
		origins = append(origins, origin)
	}
	return claims, origins, nil
}
