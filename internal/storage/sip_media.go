package storage

import "context"

type SIPDirectoryEntry struct {
	Name         string `json:"name"`
	Email        string `json:"email"`
	Extension    string `json:"extension"`
	UserID       string `json:"-"`
	CredentialID string `json:"-"`
	DomainID     string `json:"-"`
}

func (s *Store) ListSIPExtensions(ctx context.Context, tenantID string) ([]SIPDirectoryEntry, error) {
	r, err := s.db.QueryContext(ctx, s.rebind(`SELECT u.display_name,u.email,e.extension,u.id,e.credential_id,u.domain_id FROM sip_extensions e
		JOIN users u ON e.user_id=u.id AND e.tenant_id=u.tenant_id WHERE e.tenant_id=? AND u.enabled AND u.auth_source<>'resource'
		ORDER BY e.extension,u.email`), tenantID)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	rows := []SIPDirectoryEntry{}
	for r.Next() {
		var e SIPDirectoryEntry
		if err := r.Scan(&e.Name, &e.Email, &e.Extension, &e.UserID, &e.CredentialID, &e.DomainID); err != nil {
			return nil, err
		}
		rows = append(rows, e)
	}
	return rows, r.Err()
}

type SIPMedia struct {
	ID        string `json:"id"`
	TenantID  string `json:"-"`
	UserID    string `json:"-"`
	Kind      string `json:"kind"`
	Caller    string `json:"caller"`
	Recipient string `json:"recipient"`
	CreatedAt int64  `json:"created_at"`
	Seconds   int    `json:"seconds"`
}

func (s *Store) SaveSIPMedia(ctx context.Context, m SIPMedia, audio []byte) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO sip_media(id,tenant_id,user_id,kind,caller,recipient,created_at,seconds,audio)
		VALUES(?,?,NULLIF(?,''),?,?,?,?,?,?)`), m.ID, m.TenantID, m.UserID, m.Kind, m.Caller, m.Recipient, m.CreatedAt, m.Seconds, audio)
	return err
}

func (s *Store) ListSIPMedia(ctx context.Context, tenantID, userID, kind string) ([]SIPMedia, error) {
	r, err := s.db.QueryContext(ctx, s.rebind(`SELECT id,kind,caller,recipient,created_at,seconds FROM sip_media
		WHERE tenant_id=? AND kind=? AND (COALESCE(user_id,'')=?) ORDER BY created_at DESC,id DESC LIMIT 100`), tenantID, kind, userID)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	rows := []SIPMedia{}
	for r.Next() {
		var m SIPMedia
		if err := r.Scan(&m.ID, &m.Kind, &m.Caller, &m.Recipient, &m.CreatedAt, &m.Seconds); err != nil {
			return nil, err
		}
		rows = append(rows, m)
	}
	return rows, r.Err()
}

func (s *Store) ReadSIPMedia(ctx context.Context, tenantID, userID, kind, id string) ([]byte, error) {
	var audio []byte
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT audio FROM sip_media WHERE tenant_id=? AND kind=? AND COALESCE(user_id,'')=? AND id=?`), tenantID, kind, userID, id).Scan(&audio)
	return audio, mapErr(err)
}
