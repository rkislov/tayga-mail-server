// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"context"
	"slices"
	"sync"
	"time"
)

// All surviving nodes must confirm the new generation. Only a single,
// independently confirmed outage can be repaired as part of a handover.
func claimMediaNodes(ctx context.Context, room string, nodes map[*mediaNode]bool) (*mediaNode, error) {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var group sync.WaitGroup
	var mu sync.Mutex
	var failed *mediaNode
	var first error
	parallel := make(chan struct{}, 8)
	for n := range nodes {
		parallel <- struct{}{}
		group.Go(func() {
			defer func() { <-parallel }()
			if err := n.client.Advance(probe, room); err != nil {
				mu.Lock()
				if first == nil {
					first, failed = err, n
				} else {
					failed = nil
				}
				mu.Unlock()
			}
		})
	}
	group.Wait()
	if first != nil {
		return failed, first
	}
	return nil, ctx.Err()
}

// A missed renewal is not by itself proof of a server failure. Recheck
// health independently and obtain live capacity from configured nodes only.
// No room mutex is held here. A positive response from the original node
// cancels relocation, as does a cancelled request.
func probeReplacements(ctx context.Context, nodes []*mediaNode, failed *mediaNode) map[*mediaNode]int {
	probe, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	healthy := map[*mediaNode]int{}
	for _, n := range nodes {
		wg.Go(func() {
			h, err := n.client.Health(probe)
			if err != nil || !h.Ready {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			healthy[n] = 0
			if h.Capacity > 0 && h.Peers >= 0 && h.Peers <= h.Capacity {
				healthy[n] = min(n.capacity, h.Capacity-h.Peers)
			}
		})
	}
	wg.Wait()
	if _, alive := healthy[failed]; alive || ctx.Err() != nil {
		return nil
	}
	return healthy
}

func (s *Service) reconnectState(r *meetingRoom, p *member) State {
	p.expires = time.Now().Add(memberLease)
	return State{Room: r.view(), Participants: []Participant{}, Reconnect: true, Recording: r.record.Status == "recording", RecordingAutomatic: r.record.Automatic, RecordingSpeech: r.record.Speech, RecordingPart: r.record.Part, ICEServers: s.iceServers(r, p)}
}

// relocate runs under the room lock. Stage publishers stay together. If a
// webinar's stage changes, its downstream nodes are bound to the old upstream,
// so all affected receivers must move to clean nodes as well.
func (s *Service) relocate(ctx context.Context, r *meetingRoom, failed *mediaNode, free map[*mediaNode]int) error {
	now := time.Now()
	failed.unavailableUntil = now.Add(55 * time.Second)
	if failed.onUnavailable != nil {
		failed.onUnavailable(failed.unavailableUntil)
	}
	if s.beforeJoin != nil {
		s.relocating = true
		err := s.beforeJoin(r.webinar)
		s.relocating = false
		if err != nil {
			return err
		}
	}
	shard := slices.Index(r.shards, failed)
	stageLost := shard < 0 && r.stage == failed
	for _, n := range s.nodes {
		if n == failed || now.Before(n.unavailableUntil) {
			free[n] = 0
			continue
		}
		free[n] = min(free[n], n.capacity-n.used-n.reserved)
	}
	if stageLost {
		for _, p := range r.members {
			free[p.node] = 0
		}
	}
	alloc := func(cost int) *mediaNode {
		var dest *mediaNode
		for _, n := range s.nodes {
			if free[n] >= cost && (dest == nil || free[n] > free[dest]) {
				dest = n
			}
		}
		if dest != nil {
			free[dest] -= cost
		}
		return dest
	}
	stage := r.stage
	if shard >= 0 {
		for _, n := range r.shards {
			free[n] = 0
		}
		stage = alloc(r.shardSize(shard))
		if stage == nil {
			return ErrUnavailable
		}
	}
	if stageLost {
		stage = alloc(r.stageSize())
		if stage == nil {
			return ErrUnavailable
		}
	}
	// Compute the entire replacement before changing anyone's binding.
	plan := make(map[*member]*mediaNode, len(r.members))
	targets := map[*mediaNode]bool{stage: true}
	for _, p := range r.members {
		if !stageLost && p.node != failed {
			continue
		}
		if p.negotiating {
			return ErrUnavailable
		}
		target := stage
		if p.slot < 0 {
			target = alloc(1)
			if target == nil {
				return ErrUnavailable
			}
		}
		targets[target] = true
		plan[p] = target
	}
	if len(plan) == 0 && shard < 0 {
		return ErrUnavailable
	}
	if s.beforeJoin != nil {
		// Cluster commands run on an isolated service. Never issue new offers
		// before the receiving SFUs acknowledge the current coordinator.
		if _, err := claimMediaNodes(ctx, r.id, targets); err != nil {
			s.mediaErr = err
			return ErrUnavailable
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if shard >= 0 {
		size := r.shardSize(shard)
		failed.reserved -= size
		stage.reserved += size
		r.shards[shard] = stage
		r.stage = r.shards[0]
	} else if stageLost {
		failed.reserved -= r.stageSize()
		stage.reserved += r.stageSize()
		r.stage = stage
	}
	for old, dest := range plan {
		// Replace rather than mutating a pointer in use by a concurrent poll.
		// Never grant a new lease to an absent, expired or revoked participant.
		r.resumeRecording(old.id, s.recordingEnabled)
		next := *old
		next.node = dest
		next.ctx, next.cancel = context.WithCancel(s.ctx)
		old.cancel()
		if old.ready {
			next.ready, next.reconnect = false, true
			r.ready--
			if old.node != failed {
				cleanup := func() { s.release(r.id, old) }
				if s.beforeJoin != nil {
					s.afterCommit = append(s.afterCommit, cleanup)
				} else {
					go cleanup()
				}
			}
		}
		r.members[next.id], r.byUser[next.user] = &next, &next
		if next.slot >= 0 {
			r.slots[next.slot] = &next
		} else {
			old.node.used--
			dest.used++
		}
	}
	return nil
}
