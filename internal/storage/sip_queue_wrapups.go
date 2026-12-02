package storage

import "context"

type SIPQueueWrapUp struct {
	CallID      string `json:"call_id"`
	UserID      string `json:"-"`
	Queue       string `json:"queue"`
	Caller      string `json:"caller"`
	Agent       string `json:"agent,omitempty"`
	UntilMS     int64  `json:"until_ms"`
	CompletedMS int64  `json:"completed_ms"`
	Outcome     string `json:"outcome"`
	Note        string `json:"note"`
}

func (s *Store) SIPWrapupActive(ctx context.Context, tenantID, userID string, nowMS int64) (bool, error) {
	var active bool
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT EXISTS (SELECT 1 FROM sip_queue_wrapups
		WHERE tenant_id=? AND user_id=? AND completed_ms=0 AND until_ms>?)`), tenantID, userID, nowMS).Scan(&active)
	return active, err
}

func (s *Store) ActiveSIPWrapups(ctx context.Context, tenantID string, nowMS int64) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT DISTINCT user_id FROM sip_queue_wrapups
		WHERE tenant_id=? AND completed_ms=0 AND until_ms>?`), tenantID, nowMS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	active := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		active[id] = true
	}
	return active, rows.Err()
}

func (s *Store) ListSIPWrapups(ctx context.Context, tenantID, userID string) ([]SIPQueueWrapUp, error) {
	query := `SELECT w.call_id,c.queue_extension,w.caller,w.until_ms,w.completed_ms,w.outcome,w.note,
		COALESCE(NULLIF(u.display_name,''),u.email,a.agent_extension,'')
		FROM sip_queue_wrapups w JOIN sip_queue_calls c ON c.id=w.call_id
		LEFT JOIN users u ON u.id=w.user_id AND u.tenant_id=w.tenant_id
		LEFT JOIN sip_queue_call_agents a ON a.call_id=w.call_id AND a.user_id=w.user_id WHERE w.tenant_id=?`
	args := []any{tenantID}
	if userID != "" {
		query += " AND w.user_id=?"
		args = append(args, userID)
	}
	query += " ORDER BY c.queued_at_ms DESC,w.call_id DESC LIMIT 50"
	rows, err := s.db.QueryContext(ctx, s.rebind(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []SIPQueueWrapUp{}
	for rows.Next() {
		var w SIPQueueWrapUp
		if err := rows.Scan(&w.CallID, &w.Queue, &w.Caller, &w.UntilMS, &w.CompletedMS, &w.Outcome, &w.Note, &w.Agent); err != nil {
			return nil, err
		}
		result = append(result, w)
	}
	return result, rows.Err()
}

func (s *Store) CompleteSIPWrapup(ctx context.Context, tenantID, userID, callID, outcome, note string, nowMS int64) error {
	res, err := s.db.ExecContext(ctx, s.rebind(`UPDATE sip_queue_wrapups SET outcome=?,note=?,completed_ms=?
		WHERE tenant_id=? AND user_id=? AND call_id=?`), outcome, note, nowMS, tenantID, userID, callID)
	if err != nil {
		return err
	}
	updated, err := res.RowsAffected()
	if err == nil && updated == 0 {
		return ErrNotFound
	}
	return err
}
