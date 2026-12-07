package storage

import (
	"context"
	"database/sql"
	"errors"
)

type ClientCertificatePolicy struct {
	Enabled  bool
	Revision int64
}

type ClientCertificate struct {
	Fingerprint string `json:"fingerprint"`
	Label       string `json:"label"`
	Platform    string `json:"platform"`
	IssuedAt    int64  `json:"issued_at"`
	ExpiresAt   int64  `json:"expires_at"`
	Revoked     bool   `json:"revoked"`
}

func (s *Store) ClientCertificatePolicy(ctx context.Context, userID string) (ClientCertificatePolicy, error) {
	var policy ClientCertificatePolicy
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT enabled, revision FROM client_certificate_policy WHERE user_id = ?`),
		userID).Scan(&policy.Enabled, &policy.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil // Revision zero means no explicit policy has been set.
	}
	return policy, err
}

func (s *Store) SetClientCertificatePolicy(ctx context.Context, userID string, enabled bool) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO client_certificate_policy (user_id, enabled, revision)
		VALUES (?, ?, 1)
		ON CONFLICT (user_id) DO UPDATE SET enabled = excluded.enabled, revision = client_certificate_policy.revision + 1
		WHERE client_certificate_policy.enabled <> excluded.enabled`), userID, enabled)
	return err
}

func (s *Store) ListClientCertificates(ctx context.Context, userID string) ([]ClientCertificate, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT c.fingerprint, c.label, c.platform, c.issued_at, c.expires_at,
		(c.revoked OR c.revision <> p.revision OR NOT p.enabled)
		FROM client_certificates c JOIN client_certificate_policy p ON p.user_id = c.user_id
		WHERE c.user_id = ? ORDER BY c.issued_at DESC, c.fingerprint`), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	certificates := []ClientCertificate{}
	for rows.Next() {
		var c ClientCertificate
		if err := rows.Scan(&c.Fingerprint, &c.Label, &c.Platform, &c.IssuedAt, &c.ExpiresAt, &c.Revoked); err != nil {
			return nil, err
		}
		certificates = append(certificates, c)
	}
	return certificates, rows.Err()
}

func (s *Store) InsertClientCertificate(ctx context.Context, userID string, revision int64, c ClientCertificate) error {
	result, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO client_certificates
		(fingerprint, user_id, revision, label, platform, issued_at, expires_at)
		SELECT ?, p.user_id, p.revision, ?, ?, ?, ?
		FROM client_certificate_policy p JOIN users u ON u.id = p.user_id
		WHERE p.user_id = ? AND p.revision = ? AND p.enabled AND u.enabled AND (u.auth_source = '' OR u.auth_source = 'local')`),
		c.Fingerprint, c.Label, c.Platform, c.IssuedAt, c.ExpiresAt, userID, revision)
	if err != nil {
		return err
	}
	return clientCertificateRowChanged(result)
}

func (s *Store) RevokeClientCertificate(ctx context.Context, userID, fingerprint string) error {
	result, err := s.db.ExecContext(ctx, s.rebind(`UPDATE client_certificates SET revoked = TRUE WHERE user_id = ? AND fingerprint = ?`),
		userID, fingerprint)
	if err != nil {
		return err
	}
	return clientCertificateRowChanged(result)
}

func clientCertificateRowChanged(result sql.Result) error {
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return ErrNotFound
	}
	return err
}

// ClientCertificateUser also reports known inactive certificates so that an old
// bootstrap enrollment cannot override a managed certificate's revocation.
func (s *Store) ClientCertificateUser(ctx context.Context, fingerprint string, now int64) (string, bool, error) {
	var id string
	var active bool
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT c.user_id,
		(p.enabled AND c.revision = p.revision AND NOT c.revoked AND c.expires_at > ?)
		FROM client_certificates c JOIN client_certificate_policy p ON p.user_id = c.user_id
		WHERE c.fingerprint = ?`), now, fingerprint).Scan(&id, &active)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return id, active, err
}
