package storage

import "context"

type SIPExtension struct {
	UserID                string `json:"user_id"`
	TenantID              string `json:"-"`
	DomainID              string `json:"-"`
	Number                string `json:"extension"`
	DigestSHA256          string `json:"-"`
	DigestMD5             string `json:"-"`
	CredentialID          string `json:"-"`
	ForwardUserID         string `json:"-"`
	ForwardBusyUserID     string `json:"-"`
	ForwardNoAnswerUserID string `json:"-"`
	CallWaiting           bool   `json:"-"`
	DoNotDisturb          bool   `json:"-"`
}

type SIPCall struct {
	ID              string `json:"id"`
	TenantID        string `json:"-"`
	CallerID        string `json:"caller_id"`
	CalleeID        string `json:"callee_id"`
	CallerExtension string `json:"caller_extension"`
	CalleeExtension string `json:"callee_extension"`
	StartedAt       int64  `json:"started_at"`
	AnsweredAt      int64  `json:"answered_at,omitempty"`
	EndedAt         int64  `json:"ended_at"`
	Status          int    `json:"sip_status"`
	Direction       string `json:"direction,omitempty"`
	DID             string `json:"did,omitempty"`
	Trunk           string `json:"trunk,omitempty"`
}

func (s *Store) GetSIPExtension(ctx context.Context, userID string) (*SIPExtension, error) {
	return s.readSIPExtension(ctx, `WHERE e.user_id=?`, userID)
}

func (s *Store) FindSIPExtension(ctx context.Context, tenantID, extension string) (*SIPExtension, error) {
	return s.readSIPExtension(ctx, `WHERE e.tenant_id=? AND e.extension=? AND u.enabled AND u.auth_source<>'resource'`, tenantID, extension)
}

func (s *Store) readSIPExtension(ctx context.Context, filter string, args ...any) (*SIPExtension, error) {
	var e SIPExtension
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT e.user_id,e.tenant_id,u.domain_id,e.extension,e.digest_sha256,e.digest_md5,e.credential_id,
			COALESCE(p.forward_user_id,''),COALESCE(p.forward_busy_user_id,''),COALESCE(p.forward_no_answer_user_id,''),
			COALESCE(p.do_not_disturb,FALSE),COALESCE(p.call_waiting,FALSE)
		FROM sip_extensions e JOIN users u ON u.id=e.user_id AND u.tenant_id=e.tenant_id
		LEFT JOIN sip_call_preferences p ON p.user_id=e.user_id `+filter),
		args...).Scan(&e.UserID, &e.TenantID, &e.DomainID, &e.Number, &e.DigestSHA256, &e.DigestMD5,
		&e.CredentialID, &e.ForwardUserID, &e.ForwardBusyUserID, &e.ForwardNoAnswerUserID, &e.DoNotDisturb, &e.CallWaiting)
	if err != nil {
		return nil, mapErr(err)
	}
	return &e, nil
}

func (s *Store) SaveSIPExtension(ctx context.Context, user *User, e *SIPExtension) error {
	res, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO sip_extensions(user_id,tenant_id,extension,digest_sha256,digest_md5,credential_id)
		SELECT id,tenant_id,?,?,?,? FROM users WHERE id=? AND tenant_id=? AND auth_source<>'resource'
		ON CONFLICT(user_id) DO UPDATE SET extension=excluded.extension,digest_sha256=excluded.digest_sha256,
			digest_md5=excluded.digest_md5,credential_id=excluded.credential_id`), e.Number, e.DigestSHA256, e.DigestMD5, e.CredentialID, user.ID, user.TenantID)
	if err != nil {
		return mapErr(err)
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Store) DeleteSIPExtension(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM sip_extensions WHERE user_id=?`), userID)
	return err
}

func (s *Store) SaveSIPCall(ctx context.Context, c SIPCall) error {
	if c.Direction != "" {
		userID := c.CallerID
		if c.Direction == "inbound" {
			userID = c.CalleeID
		}
		_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO sip_trunk_calls
			(id,tenant_id,user_id,direction,did,caller_extension,callee_extension,started_at,answered_at,ended_at,status,trunk)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`), c.ID, c.TenantID, userID, c.Direction,
			c.DID, c.CallerExtension, c.CalleeExtension, c.StartedAt, c.AnsweredAt, c.EndedAt, c.Status, c.Trunk)
		return err
	}
	_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO sip_calls
		(id,tenant_id,caller_id,callee_id,caller_extension,callee_extension,started_at,answered_at,ended_at,status)
		VALUES (?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`), c.ID, c.TenantID, c.CallerID, c.CalleeID,
		c.CallerExtension, c.CalleeExtension, c.StartedAt, c.AnsweredAt, c.EndedAt, c.Status)
	return err
}

func (s *Store) ListSIPCalls(ctx context.Context, tenantID, userID string) ([]SIPCall, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT id,caller_id,callee_id,caller_extension,callee_extension,
		started_at,answered_at,ended_at,status,'' AS direction,'' AS did,'' AS trunk FROM sip_calls WHERE tenant_id=? AND (caller_id=? OR callee_id=?)
		UNION ALL SELECT id,CASE WHEN direction='outbound' THEN user_id ELSE '' END,
		CASE WHEN direction='inbound' THEN user_id ELSE '' END,caller_extension,callee_extension,started_at,answered_at,ended_at,status,direction,did,trunk
		FROM sip_trunk_calls WHERE tenant_id=? AND user_id=? ORDER BY started_at DESC,id DESC LIMIT 100`), tenantID, userID, userID, tenantID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	calls := []SIPCall{}
	for rows.Next() {
		var c SIPCall
		if err := rows.Scan(&c.ID, &c.CallerID, &c.CalleeID, &c.CallerExtension, &c.CalleeExtension,
			&c.StartedAt, &c.AnsweredAt, &c.EndedAt, &c.Status, &c.Direction, &c.DID, &c.Trunk); err != nil {
			return nil, err
		}
		calls = append(calls, c)
	}
	return calls, rows.Err()
}
