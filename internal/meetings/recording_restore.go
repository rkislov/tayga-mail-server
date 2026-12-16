// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
)

// Keep abandoned parts independently of the active recording. A second
// failover, an explicit stop or a new recording must not erase the first one.
// No credentials, scope or endpoint from a snapshot are used for delivery.
type restorePart struct {
	ID      string `json:"id"`
	GroupID string `json:"group_id"`
	Part    int    `json:"part"`
	RetryMS int64  `json:"retry_ms,omitempty"`
	Backoff uint8  `json:"backoff,omitempty"`
}

func validRestores(parts []restorePart, rec recordingState) bool {
	if len(parts) == 0 {
		return true
	}
	active := rec.Status == "recording" || rec.Status == "processing"
	if rec.GroupID == "" || len(parts) > meetingmedia.MaxArchiveParts || active && len(parts) == meetingmedia.MaxArchiveParts {
		return false
	}
	type position struct {
		group string
		part  int
	}
	seen := make(map[string]bool)
	positions := make(map[position]bool)
	for _, p := range parts {
		key := position{p.GroupID, p.Part}
		if !validSnapshotID(p.ID) || !validSnapshotID(p.GroupID) || p.Part < 1 || p.Part > meetingmedia.MaxArchiveParts ||
			(p.Part == 1) != (p.ID == p.GroupID) || seen[p.ID] || positions[key] ||
			p.RetryMS < 0 || p.Backoff > 3 || (p.RetryMS == 0) != (p.Backoff == 0) ||
			p.ID == rec.ID && (active || p.GroupID != rec.GroupID || p.Part != rec.Part) ||
			p.GroupID == rec.GroupID && p.ID != rec.ID && p.Part >= rec.Part {
			return false
		}
		seen[p.ID], positions[key] = true, true
	}
	return true
}

func (r *meetingRoom) ackRestore(part restorePart) {
	r.restores = slices.DeleteFunc(r.restores, func(p restorePart) bool {
		return p.ID == part.ID && p.GroupID == part.GroupID && p.Part == part.Part
	})
}

// Called with the standalone room lock held or on the transaction's private
// room. Expired attempts survive coordinator crashes. On handover the new
// coordinator can immediately retry using its own generation.
func (s *Service) scheduleRestores(ctx context.Context, r *meetingRoom, now time.Time, takeover bool, acknowledge func(restorePart)) {
	if len(r.restores) == 0 {
		return
	}
	if takeover {
		for i := range r.restores {
			r.restores[i].RetryMS, r.restores[i].Backoff = 0, 0
		}
	}
	var clients []meetingmedia.Client
	// Prefer the oldest due part. Bound both the work per poll and the
	// number of background calls even during a site-wide outage.
	for range 2 {
		index := -1
		for i, p := range r.restores {
			if p.RetryMS <= now.UnixMilli() && (index < 0 || p.RetryMS < r.restores[index].RetryMS) {
				index = i
			}
		}
		if index < 0 {
			return
		}
		if clients == nil {
			for _, n := range s.nodes {
				if n.client.HTTP != nil {
					clients = append(clients, n.client)
				}
			}
		}
		p := &r.restores[index]
		p.RetryMS = now.Add((15 * time.Second) << p.Backoff).UnixMilli()
		p.Backoff = min(p.Backoff+1, 3)
		part, room := *p, r.id
		cmd := meetingmedia.RestoreCapture{Scope: meetingmedia.ArchiveScope(r.tenant, r.owner, room), GroupID: part.GroupID, Part: part.Part}
		run := func() {
			if deliverRestore(ctx, clients, room+"/restore-recording/"+part.ID, cmd) {
				acknowledge(part)
			}
		}
		if s.beforeJoin != nil {
			s.afterCommit = append(s.afterCommit, run)
		} else {
			go run()
		}
	}
}

func (s *Service) retryStandalone(r *meetingRoom, now time.Time) {
	if s.beforeJoin == nil && len(r.restores) > 0 {
		s.scheduleRestores(s.ctx, r, now, false, func(part restorePart) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.rooms[r.id] == r {
				r.ackRestore(part)
			}
		})
	}
}

// Shared across all isolated transactions. At most eight parts and eight
// nodes per part. On saturation the snapshot still contains the next retry.
var restoreSlots = make(chan struct{}, 8)

func deliverRestore(ctx context.Context, clients []meetingmedia.Client, path string, cmd meetingmedia.RestoreCapture) bool {
	select {
	case restoreSlots <- struct{}{}:
		defer func() { <-restoreSlots }()
	default:
		return false
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var accepted atomic.Bool
	var workers sync.WaitGroup
	for i := range min(8, len(clients)) {
		workers.Go(func() {
			for j := i; j < len(clients) && ctx.Err() == nil; j += 8 {
				call, stop := context.WithTimeout(ctx, 3*time.Second)
				err := clients[j].Call(call, http.MethodPut, path, cmd, nil)
				stop()
				// Only the standby can accept. A 404 from an unrelated node
				// or a stale generation must not discard the intent.
				if err == nil {
					accepted.Store(true)
					cancel()
					return
				}
			}
		})
	}
	workers.Wait()
	return accepted.Load()
}
