// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/storage"
)

// Only the sanitized event is queued. A separate internal UUID allows an
// admin read to resolve system folders against this user's mailbox list.
type savedDiagnostic struct {
	DiagnosticEvent
	MailboxID string `json:"mailbox_id,omitempty"`
}

type pendingDiagnostic struct {
	event         DiagnosticEvent
	user, summary string
	results       []storage.FlowSyncResult
}

type diagnosticWriter struct {
	started          time.Time
	stop, done, wake chan struct{}
	// Protected by Diagnostics.mu. No JSON or SQL in the request path.
	pending     []pendingDiagnostic
	unavailable bool
	dropped     time.Time
}

func (w *diagnosticWriter) enqueue(user string, e DiagnosticEvent, synced bool, results []storage.FlowSyncResult) {
	if len(w.pending) >= 4096 {
		w.dropped = e.At
		return
	}
	p := pendingDiagnostic{user: user, event: e, results: results}
	if e.Code != "" {
		p.summary = "failure"
	} else if synced {
		p.summary = e.Protocol
	}
	w.pending = append(w.pending, p)
	if len(w.pending) == storage.FlowDiagnosticBatch {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
}

// HistoryReady distinguishes missing recent diagnostics from a healthy inbox.
func (d *Diagnostics) HistoryReady() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	w := d.writer
	return d.enabled && w != nil && !w.unavailable && time.Since(w.dropped) > 15*time.Minute
}

// StartHistory binds the writer to the HTTP server lifetime. Stop it after
// serving HTTP and before closing SQL. A zero-value collector stays in-memory.
func (d *Diagnostics) StartHistory(store storage.Driver, log *slog.Logger) func() {
	w := &diagnosticWriter{started: time.Now().UTC(), stop: make(chan struct{}), done: make(chan struct{}), wake: make(chan struct{}, 1)}
	d.mu.Lock()
	d.writer = w
	d.mu.Unlock()
	go d.runHistory(w, store, log)
	return sync.OnceFunc(func() {
		d.mu.Lock()
		d.writer = nil
		d.mu.Unlock()
		close(w.stop)
		<-w.done
	})
}

func (d *Diagnostics) runHistory(w *diagnosticWriter, store storage.Driver, log *slog.Logger) {
	defer close(w.done)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	var nextSweep time.Time
	sweep := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := store.PurgeFlowDiagnostics(ctx, time.Now().Add(-diagnosticWindow)); err != nil {
			log.Warn("FlowSync history cleanup failed", "error", err)
		}
		nextSweep = time.Now().Add(5 * time.Minute)
	}
	sweep()
	for {
		stopping := false
		select {
		case <-w.stop:
			stopping = true
		case <-tick.C:
			if time.Now().After(nextSweep) {
				sweep()
			}
		case <-w.wake:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := d.flushHistory(ctx, w, store)
		cancel()
		d.mu.Lock()
		firstFailure := !w.unavailable && err != nil
		w.unavailable = err != nil
		d.mu.Unlock()
		if firstFailure || (stopping && err != nil) {
			log.Warn("FlowSync history flush failed", "error", err)
		}
		if stopping {
			return
		}
	}
}

func (d *Diagnostics) flushHistory(ctx context.Context, w *diagnosticWriter, store storage.Driver) error {
	// Bound a flush even when new requests arrive faster than storage writes.
	d.mu.Lock()
	left := len(w.pending)
	d.mu.Unlock()
	for left > 0 {
		n := min(left, storage.FlowDiagnosticBatch)
		d.mu.Lock()
		batch := w.pending[:n]
		d.mu.Unlock()
		rows := make([]storage.FlowDiagnostic, 0, n)
		for _, p := range batch {
			v := savedDiagnostic{DiagnosticEvent: p.event}
			if p.event.mailbox != uuid.Nil {
				v.MailboxID = p.event.mailbox.String()
			}
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			rows = append(rows, storage.FlowDiagnostic{UserID: p.user, RequestID: p.event.RequestID, At: p.event.At, Summary: p.summary, Details: string(raw), Sync: p.results})
		}
		if err := store.WriteFlowDiagnostics(ctx, rows, w.started); err != nil {
			return err // leave the batch queued for a retry
		}
		d.mu.Lock()
		clear(w.pending[:n])
		w.pending = w.pending[n:]
		d.mu.Unlock()
		left -= n
	}
	return nil
}

// Combine fresh in-memory requests with persisted events. The same request
// can be present in both sources while a background flush completes.
func (s *DiagnosticSnapshot) mergeHistory(ctx context.Context, store storage.Driver, user string, cutoff time.Time) {
	rows, err := store.ReadFlowDiagnostics(ctx, user, cutoff)
	if err != nil {
		s.HistoryIncomplete = true
		return
	}
	seen := make(map[string]bool, len(s.Events)+len(rows))
	for _, e := range s.Events {
		seen[e.RequestID] = true
	}
	for _, row := range rows {
		if row.UserID != user || row.At.Before(cutoff) || seen[row.RequestID] {
			continue
		}
		var v savedDiagnostic
		if err := json.Unmarshal([]byte(row.Details), &v); err != nil || v.RequestID != row.RequestID {
			s.HistoryIncomplete = true
			continue
		}
		e := v.DiagnosticEvent
		e.At = row.At
		e.BeforeStart = e.At.Before(*s.StartedAt)
		e.mailbox, _ = uuid.Parse(v.MailboxID)
		seen[e.RequestID] = true
		s.Events = append(s.Events, e)
		if e.Code != "" {
			if s.LastFailure == nil || e.At.After(s.LastFailure.At) {
				s.LastFailure = &e
			}
		} else if row.Summary == e.Protocol && e.At.After(s.LastSync[e.Protocol].At) {
			s.LastSync[e.Protocol] = e
		}
	}
	sort.SliceStable(s.Events, func(i, j int) bool { return s.Events[i].At.After(s.Events[j].At) })
	events := s.Events[:0]
	count := map[bool]int{}
	for _, e := range s.Events {
		if count[e.BeforeStart] < diagnosticEvents {
			events = append(events, e)
			count[e.BeforeStart]++
		}
	}
	s.Events = events
}
