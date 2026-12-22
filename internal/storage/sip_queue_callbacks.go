package storage

import (
	"context"
	"errors"
)

const (
	SIPCallbackWaiting   = "waiting"
	SIPCallbackDialing   = "dialing"
	SIPCallbackCompleted = "completed"
	SIPCallbackFailed    = "failed"
	SIPCallbackExpired   = "expired"
	SIPCallbackCancelled = "cancelled"
)

var ErrSIPCallbackQueueFull = errors.New("SIP callback queue is full or the caller already has a request")

type SIPQueueCallback struct {
	ID           string `json:"id"`
	TenantID     string `json:"-"`
	Extension    string `json:"extension"`
	Number       string `json:"number"`
	UserID       string `json:"-"`
	QueuedMS     int64  `json:"queued_ms"`
	ExpiresMS    int64  `json:"expires_ms"`
	Status       string `json:"status"`
	Reason       string `json:"reason,omitempty"`
	Attempts     int    `json:"attempts"`
	MaxAttempts  int    `json:"max_attempts"`
	RetrySeconds int    `json:"retry_seconds"`
	NextMS       int64  `json:"next_ms,omitempty"`
	ParentID     string `json:"-"`
	Reissued     bool   `json:"reissued,omitempty"`
	FinishedMS   int64  `json:"finished_ms,omitempty"`
}

func (s *Store) SaveSIPQueueCallback(ctx context.Context, call SIPQueueCallback) error {
	if call.MaxAttempts == 0 {
		call.MaxAttempts = 1
	}
	if call.RetrySeconds == 0 {
		call.RetrySeconds = 60
	}
	result, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO sip_queue_callbacks
		(id,tenant_id,extension,number,user_id,queued_ms,expires_ms,max_attempts,retry_seconds,parent_id)
		SELECT ?,?,?,?,?,?,?,?,?,?
		WHERE (SELECT count(*) FROM sip_queue_callbacks
			WHERE tenant_id=? AND extension=? AND status IN ('waiting','dialing')) < 32
		ON CONFLICT DO NOTHING`), call.ID, call.TenantID, call.Extension, call.Number, call.UserID, call.QueuedMS,
		call.ExpiresMS, call.MaxAttempts, call.RetrySeconds, call.ParentID, call.TenantID, call.Extension)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrSIPCallbackQueueFull
	}
	return err
}

func (s *Store) BeginSIPQueueCallback(ctx context.Context, tenantID, id string, nowMS int64) (bool, error) {
	result, err := s.db.ExecContext(ctx, s.rebind(`UPDATE sip_queue_callbacks SET status='dialing', attempts=attempts+1, next_ms=0, reason=''
		WHERE tenant_id=? AND id=? AND status='waiting' AND attempts<max_attempts AND expires_ms>? AND next_ms<=?`), tenantID, id, nowMS, nowMS)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// Compare the previous state and attempt number so a late worker cannot
// reschedule a newer attempt or revive a cancelled request.
func (s *Store) RescheduleSIPQueueCallback(ctx context.Context, call SIPQueueCallback, from, reason string, nextMS int64) (bool, error) {
	result, err := s.db.ExecContext(ctx, s.rebind(`UPDATE sip_queue_callbacks
	 SET status='waiting',next_ms=?,reason=? WHERE tenant_id=? AND id=? AND status=? AND attempts=? AND next_ms=? AND attempts<max_attempts AND expires_ms>?`),
		nextMS, reason, call.TenantID, call.ID, from, call.Attempts, call.NextMS, nextMS)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (s *Store) GetSIPQueueCallback(ctx context.Context, tenantID, id string) (SIPQueueCallback, error) {
	items, err := s.listSIPQueueCallbacks(ctx, `WHERE tenant_id=? AND id=?`, tenantID, id)
	if err != nil {
		return SIPQueueCallback{}, err
	}
	if len(items) == 0 {
		return SIPQueueCallback{}, ErrNotFound
	}
	return items[0], nil
}

func (s *Store) EndSIPQueueCallback(ctx context.Context, call SIPQueueCall, agents map[string]SIPQueueCallAgent, from, status, reason string, finishedMS int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, s.rebind(`UPDATE sip_queue_callbacks
		SET status=?,reason=?,finished_ms=?,next_ms=0 WHERE tenant_id=? AND id=? AND status=?`),
		status, reason, finishedMS, call.TenantID, call.ID, from)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if err := s.saveSIPQueueCall(ctx, tx, call, agents); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RestoreSIPQueueCallbacks(ctx context.Context, nowMS int64) ([]SIPQueueCallback, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO sip_queue_calls
		(id,tenant_id,queue_extension,queued_at_ms,answered,wait_ms,talk_ms)
		SELECT id,tenant_id,extension,queued_ms,FALSE,0,0 FROM sip_queue_callbacks
		WHERE status='dialing' OR (status='waiting' AND expires_ms<=?) ON CONFLICT(id) DO NOTHING`), nowMS); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE sip_queue_callbacks
		SET status=CASE status WHEN 'dialing' THEN 'failed' ELSE 'expired' END,
		    reason=CASE status WHEN 'dialing' THEN 'interrupted' ELSE 'wait_timeout' END,finished_ms=?,next_ms=0
		WHERE status='dialing' OR (status='waiting' AND expires_ms<=?)`), nowMS, nowMS); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.listSIPQueueCallbacks(ctx, `WHERE status='waiting' ORDER BY queued_ms,id`)
}

func (s *Store) ListSIPQueueCallbacks(ctx context.Context, tenantID string) ([]SIPQueueCallback, error) {
	return s.listSIPQueueCallbacks(ctx, `WHERE tenant_id=?
		ORDER BY CASE status WHEN 'waiting' THEN 0 WHEN 'dialing' THEN 0 ELSE 1 END,queued_ms DESC,id LIMIT 100`, tenantID)
}

func (s *Store) listSIPQueueCallbacks(ctx context.Context, filter string, args ...any) ([]SIPQueueCallback, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT id,tenant_id,extension,number,user_id,queued_ms,expires_ms,status,reason,finished_ms,
		attempts,max_attempts,retry_seconds,next_ms,parent_id,EXISTS(SELECT 1 FROM sip_queue_callbacks child WHERE child.tenant_id=c.tenant_id AND child.parent_id=c.id AND child.parent_id<>'')
		FROM sip_queue_callbacks c `+filter), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []SIPQueueCallback{}
	for rows.Next() {
		var call SIPQueueCallback
		if err := rows.Scan(&call.ID, &call.TenantID, &call.Extension, &call.Number, &call.UserID, &call.QueuedMS,
			&call.ExpiresMS, &call.Status, &call.Reason, &call.FinishedMS, &call.Attempts, &call.MaxAttempts, &call.RetrySeconds, &call.NextMS, &call.ParentID, &call.Reissued); err != nil {
			return nil, err
		}
		result = append(result, call)
	}
	return result, rows.Err()
}
