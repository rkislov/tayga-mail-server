package sipserver

import (
	"context"
	"errors"
	"time"

	"github.com/tayga/tms/internal/storage"
)

var ErrCallbackChanged = errors.New("callback is no longer available for this action")

// ControlCallback accepts an existing ID only. A supervisor cannot supply a
// new destination, tenant routing rule, agent or caller ID.
func (s *Server) ControlCallback(ctx context.Context, tenant, id, action string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	row, err := s.store.GetSIPQueueCallback(ctx, tenant, id)
	if err != nil {
		return err
	}
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	now := time.Now()
	if action == "redial" {
		if row.Reissued || (row.Status != storage.SIPCallbackFailed && row.Status != storage.SIPCallbackExpired) || row.Reason == "destination_rejected" {
			return ErrCallbackChanged
		}
		voice := s.routing.active.Load().voice[tenant]
		if voice == nil || voice.queues[row.Extension] == nil {
			return ErrCallbackChanged
		}
		cfg := voice.queues[row.Extension].Callback
		if cfg == nil || row.UserID == "" && !allowedCallbackNumber(cfg, row.Number) {
			return ErrCallbackChanged
		}
		next := storage.SIPQueueCallback{ID: storage.NewID(), ParentID: row.ID, TenantID: tenant, Extension: row.Extension,
			Number: row.Number, UserID: row.UserID, QueuedMS: now.UnixMilli(), ExpiresMS: now.Add(queueCallbackLifetime).UnixMilli(),
			Status: storage.SIPCallbackWaiting, MaxAttempts: 1, RetrySeconds: 60}
		if err := s.store.SaveSIPQueueCallback(ctx, next); err != nil {
			return err
		}
		job := &queueCallback{SIPQueueCallback: next, agents: map[string]storage.SIPQueueCallAgent{}, ready: true}
		s.callbacks[next.ID] = job
		s.appendWaitingCallback(job)
		return nil
	}
	job := s.callbacks[id]
	if job == nil || job.TenantID != tenant || row.Status != storage.SIPCallbackWaiting || row.ExpiresMS <= now.UnixMilli() {
		return ErrCallbackChanged
	}
	switch action {
	case "cancel":
		call := storage.SIPQueueCall{ID: id, TenantID: tenant, Extension: row.Extension, QueuedAtMS: row.QueuedMS}
		err := s.store.EndSIPQueueCallback(ctx, call, nil, storage.SIPCallbackWaiting, storage.SIPCallbackCancelled, "supervisor", now.UnixMilli())
		if errors.Is(err, storage.ErrNotFound) {
			return ErrCallbackChanged
		}
		if err != nil {
			return err
		}
		if job.stopOffer != nil {
			job.stopOffer()
		}
		s.removeWaitingCall(job.key(), id)
		delete(s.callbacks, id)
	case "now":
		if job.running || job.result != nil || row.NextMS <= now.UnixMilli() {
			return ErrCallbackChanged
		}
		ok, err := s.store.RescheduleSIPQueueCallback(ctx, row, row.Status, row.Reason, 0)
		if err != nil {
			return err
		}
		if !ok {
			return ErrCallbackChanged
		}
		job.NextMS, job.retryAt = 0, time.Time{}
		s.appendWaitingCallback(job)
	default:
		return ErrCallbackChanged
	}
	return nil
}
