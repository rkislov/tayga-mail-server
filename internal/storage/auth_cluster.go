package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"time"
)

func authStateHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreateOIDCState persists only a digest of the bearer state, so callbacks can
// land on another backend. Expired states are pruned without a singleton job.
func (s *Store) CreateOIDCState(ctx context.Context, token, domain string, expires time.Time) error {
	cleanup := `DELETE FROM oidc_states WHERE expires_at < ?`
	if s.dialect == DialectPostgres {
		cleanup = `DELETE FROM oidc_states WHERE expires_at < ?`
	}
	if _, err := s.db.ExecContext(ctx, s.rebind(cleanup), time.Now().UTC()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO oidc_states (token_hash, domain, expires_at) VALUES (?, ?, ?)`), authStateHash(token), domain, expires.UTC())
	return err
}

func (s *Store) ConsumeOIDCState(ctx context.Context, token string) (string, error) {
	var domain string
	q := `DELETE FROM oidc_states WHERE token_hash = ? AND expires_at > ? RETURNING domain`
	args := []any{authStateHash(token), time.Now().UTC()}
	if s.dialect == DialectPostgres {
		q = `DELETE FROM oidc_states WHERE token_hash = ? AND expires_at > clock_timestamp() RETURNING domain`
		args = args[:1]
	}
	err := s.db.QueryRowContext(ctx, s.rebind(q), args...).Scan(&domain)
	if err == sql.ErrNoRows {
		err = ErrNotFound
	}
	return domain, err
}

// RotateOAuthToken atomically replaces a single unexpired refresh token. A
// concurrent loser cannot issue an extra pair or revoke the winning pair.
func (s *Store) RotateOAuthToken(ctx context.Context, previous string, next *OAuthToken) error {
	now := time.Now().UTC()
	q := `UPDATE oauth_tokens SET access_token=?, refresh_token=?, expires_at=?, refresh_expires_at=?, created_at=? WHERE refresh_token=? AND user_id=? AND refresh_expires_at>? AND EXISTS (SELECT 1 FROM users WHERE users.id=oauth_tokens.user_id AND users.enabled=?)`
	args := []any{next.AccessToken, next.RefreshToken, next.ExpiresAt, next.RefreshExpiresAt, now, previous, next.UserID, now, true}
	if s.dialect == DialectPostgres {
		q = `UPDATE oauth_tokens SET access_token=?, refresh_token=?, expires_at=?, refresh_expires_at=?, created_at=clock_timestamp() WHERE refresh_token=? AND user_id=? AND refresh_expires_at>clock_timestamp() AND EXISTS (SELECT 1 FROM users WHERE users.id=oauth_tokens.user_id AND users.enabled=TRUE)`
		args = []any{next.AccessToken, next.RefreshToken, next.ExpiresAt, next.RefreshExpiresAt, previous, next.UserID}
	}
	result, err := s.db.ExecContext(ctx, s.rebind(q), args...)
	return requireAuthRow(result, err)
}

func requireAuthRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrNotFound
	}
	return err
}

func (s *Store) ConsumeMFAChallenge(ctx context.Context, token, userID string) error {
	q := `DELETE FROM mfa_challenges WHERE token=? AND user_id=? AND expires_at>?`
	args := []any{token, userID, time.Now().UTC()}
	if s.dialect == DialectPostgres {
		q = `DELETE FROM mfa_challenges WHERE token=? AND user_id=? AND expires_at>clock_timestamp()`
		args = args[:2]
	}
	result, err := s.db.ExecContext(ctx, s.rebind(q), args...)
	return requireAuthRow(result, err)
}

func (s *Store) ConsumeWebAuthnSession(ctx context.Context, id, kind, userID string) error {
	q := `DELETE FROM webauthn_sessions WHERE id=? AND kind=? AND user_id=? AND expires_at>?`
	args := []any{id, kind, userID, time.Now().UTC()}
	if s.dialect == DialectPostgres {
		q = `DELETE FROM webauthn_sessions WHERE id=? AND kind=? AND user_id=? AND expires_at>clock_timestamp()`
		args = args[:3]
	}
	result, err := s.db.ExecContext(ctx, s.rebind(q), args...)
	return requireAuthRow(result, err)
}

// CAS protects one-use recovery codes across backends and concurrent requests.
func (s *Store) ConsumeMFABackupCode(ctx context.Context, previous *UserMFA, remaining string) error {
	result, err := s.db.ExecContext(ctx, s.rebind(`UPDATE user_mfa SET backup_codes=?, updated_at=? WHERE user_id=? AND backup_codes=? AND totp_secret=? AND totp_enabled=?`), remaining, time.Now().UTC(), previous.UserID, previous.BackupCodes, previous.TOTPSecret, previous.TOTPEnabled)
	return requireAuthRow(result, err)
}
