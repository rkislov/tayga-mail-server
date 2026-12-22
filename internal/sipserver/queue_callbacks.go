package sipserver

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

const queueCallbackLifetime = 30 * time.Minute

var errQueueCallbackRequested = errors.New("caller chose a queue callback")

type callbackChoice struct {
	mu        sync.Mutex
	requested bool
	connected bool
}

func (c *callbackChoice) watchDigit(ctx context.Context, digit byte, digits <-chan byte, cancel context.CancelCauseFunc) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case key := <-digits:
			if key == digit {
				c.mu.Lock()
				if !c.connected && ctx.Err() == nil {
					c.requested = true
					cancel(errQueueCallbackRequested)
				}
				c.mu.Unlock()
				return
			}
		}
	}
}

func (c *callbackChoice) connect() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connected = !c.requested
	return c.connected
}

func (c *callbackChoice) requestedCallback() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requested
}

type queueCallback struct {
	storage.SIPQueueCallback
	agents         map[string]storage.SIPQueueCallAgent
	ready, running bool
	recoveryUntil  time.Time
	retryAt        time.Time
	result         *queueCallbackResult
	stopOffer      context.CancelFunc
}

func (c *queueCallback) key() queueKey { return queueKey{c.TenantID, c.Extension} }

type queueCallbackResult struct {
	from, status, reason string
	waitMS, talkMS       int64
	wrap                 *storage.SIPQueueWrapUp
	release              func()
	retry                bool
	nextMS               int64
}

func acceptsCallback(queue *VoiceQueue, call *storage.SIPCall) bool {
	if queue.Callback == nil {
		return false
	}
	if call.CallerID != "" {
		return validExtension(call.CallerExtension)
	}
	return call.Direction == "inbound" && allowedCallbackNumber(queue.Callback, call.CallerExtension)
}

func allowedCallbackNumber(configured *QueueCallbackConfig, number string) bool {
	return configured.Trunk != "" && config.IsSIPTrunkNumber(number) &&
		slices.ContainsFunc(configured.Prefixes, func(prefix string) bool { return strings.HasPrefix(number, prefix) })
}

func setCallbackPolicy(item *storage.SIPQueueCallback, c *QueueCallbackConfig) {
	item.MaxAttempts = max(1, c.MaxAttempts)
	item.RetrySeconds = c.RetrySeconds
	if item.RetrySeconds == 0 {
		item.RetrySeconds = 60
	}
}

func (s *Server) enqueueCallback(call *storage.SIPCall, visit *queueVisit) error {
	item := storage.SIPQueueCallback{
		ID: call.ID, TenantID: call.TenantID, Extension: visit.queue.Extension, Number: call.CallerExtension,
		UserID: call.CallerID, QueuedMS: visit.entered.UnixMilli(), ExpiresMS: time.Now().Add(queueCallbackLifetime).UnixMilli(),
		Status: storage.SIPCallbackWaiting,
	}
	setCallbackPolicy(&item, visit.queue.Callback)
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	job := &queueCallback{SIPQueueCallback: item, agents: visit.agents}
	if !slices.Contains(s.queueWaiting[job.key()], job.ID) {
		return errQueueWaitTimeout
	}
	if err := s.store.SaveSIPQueueCallback(ctx, item); err != nil {
		return err
	}
	s.callbacks[job.ID] = job
	return nil
}

func (s *Server) releaseCallback(id string) {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	if job := s.callbacks[id]; job != nil {
		job.ready = true
	}
}

func (s *Server) restoreQueueCallbacks(ctx context.Context) error {
	now := time.Now()
	items, err := s.store.RestoreSIPQueueCallbacks(ctx, now.UnixMilli())
	if err != nil {
		return err
	}
	for _, item := range items {
		job := &queueCallback{
			SIPQueueCallback: item, agents: map[string]storage.SIPQueueCallAgent{}, ready: true,
			recoveryUntil: now.Add(30 * time.Second),
		}
		s.callbacks[job.ID] = job
		key := job.key()
		if item.NextMS <= now.UnixMilli() {
			s.queueWaiting[key] = append(s.queueWaiting[key], job.ID)
		}
	}
	return nil
}

func (s *Server) watchQueueCallbacks() {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-ticker.C:
			s.queueMu.Lock()
			for _, job := range s.callbacks {
				if job.running || !job.ready || now.Before(job.retryAt) {
					continue
				}
				if job.NextMS > 0 && job.result == nil {
					if now.UnixMilli() < job.NextMS && now.UnixMilli() < job.ExpiresMS {
						continue
					}
					s.appendWaitingCallback(job)
				}
				waiting := s.queueWaiting[job.key()]
				head := len(waiting) > 0 && waiting[0] == job.ID
				if head || job.result != nil || now.UnixMilli() >= job.ExpiresMS {
					job.running = true
					ctx, stop := context.WithCancel(s.ctx)
					job.stopOffer = stop
					s.handlers.Go(func() { defer stop(); s.runQueueCallback(ctx, job) })
				}
			}
			s.queueMu.Unlock()
		}
	}
}

// Hold queueMu. Delayed retries must not occupy the head of the live queue.
func (s *Server) appendWaitingCallback(job *queueCallback) {
	key := job.key()
	if !slices.Contains(s.queueWaiting[key], job.ID) {
		s.queueWaiting[key] = append(s.queueWaiting[key], job.ID)
	}
}

func (s *Server) runQueueCallback(offerCtx context.Context, job *queueCallback) {
	result := job.result
	if result == nil {
		result = s.tryQueueCallback(offerCtx, job)
		if result != nil && result.retry && job.Attempts < job.MaxAttempts {
			due := time.Now().Add(time.Duration(job.RetrySeconds) * time.Second).UnixMilli()
			if due < job.ExpiresMS {
				result.nextMS = due
			}
		}
	}
	var persisted bool
	if result != nil {
		call := storage.SIPQueueCall{
			ID: job.ID, TenantID: job.TenantID, Extension: job.Extension, QueuedAtMS: job.QueuedMS,
			Answered: result.status == storage.SIPCallbackCompleted, WaitMS: result.waitMS, TalkMS: result.talkMS, WrapUp: result.wrap,
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		var err error
		if result.nextMS > 0 {
			var changed bool
			changed, err = s.store.RescheduleSIPQueueCallback(ctx, job.SIPQueueCallback, result.from, result.reason, result.nextMS)
			if err == nil && !changed {
				err = storage.ErrNotFound
			}
		} else {
			err = s.store.EndSIPQueueCallback(ctx, call, job.agents, result.from, result.status, result.reason, time.Now().UnixMilli())
		}
		cancel()
		if result.release != nil {
			result.release()
			result.release = nil
		}
		persisted = err == nil || errors.Is(err, storage.ErrNotFound)
		if errors.Is(err, storage.ErrNotFound) {
			result.nextMS = 0
		}
		if !persisted {
			s.log.Warn("cannot finish SIP queue callback", "queue", job.Extension, "error", err)
		}
	}
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	if s.callbacks[job.ID] != job {
		return
	}
	job.stopOffer = nil
	if persisted && result.nextMS > 0 {
		s.removeWaitingCall(job.key(), job.ID)
		job.NextMS, job.Reason = result.nextMS, result.reason
		job.running, job.result, job.retryAt = false, nil, time.Time{}
		return
	}
	if persisted {
		delete(s.callbacks, job.ID)
		s.removeWaitingCall(job.key(), job.ID)
		return
	}
	job.result = result
	job.running = false
	job.retryAt = time.Now().Add(2 * time.Second)
}
