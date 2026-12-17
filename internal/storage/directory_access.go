package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

type DirectoryUser struct{ ID, Email string }

type DirectoryState struct{ Checked, Until, Revoked int64 }

func (s *Store) DirectoryState(ctx context.Context, id string) (v DirectoryState, err error) {
	err = s.db.QueryRowContext(ctx, s.rebind(`SELECT checked_ms,valid_until_ms,revoked_ms FROM directory_access WHERE user_id=?`), id).Scan(&v.Checked, &v.Until, &v.Revoked)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

// Poll only active directory identities and tokens predating this migration.
func (s *Store) DirectoryDue(ctx context.Context, domain string, before int64, after string, limit int) ([]DirectoryUser, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT u.id,u.email FROM users u JOIN domains d ON d.id=u.domain_id
 LEFT JOIN directory_access a ON a.user_id=u.id WHERE d.name=? AND u.auth_source='ldap' AND u.id>?
 AND ((a.valid_until_ms>0 AND a.valid_until_ms<=?) OR (a.user_id IS NULL AND EXISTS (SELECT 1 FROM oauth_tokens t WHERE t.user_id=u.id)))
 ORDER BY u.id LIMIT ?`), domain, after, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DirectoryUser
	for rows.Next() {
		var u DirectoryUser
		if err := rows.Scan(&u.ID, &u.Email); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// An older response from a slow replica must never overwrite a later decision.
// Expiry breaks continuity: tokens issued before an outage cannot be revived.
func (s *Store) SaveDirectoryState(ctx context.Context, id string, checked, until int64) (DirectoryState, error) {
	var v DirectoryState
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return v, err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	if until <= now {
		until = 0
	}
	revoked := int64(0)
	if until == 0 {
		revoked = now
	}
	err = tx.QueryRowContext(ctx, s.rebind(`INSERT INTO directory_access(user_id,checked_ms,valid_until_ms,revoked_ms)
 VALUES (?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET
 checked_ms=excluded.checked_ms,valid_until_ms=excluded.valid_until_ms,
 revoked_ms=CASE WHEN excluded.valid_until_ms=0 OR (directory_access.valid_until_ms>0 AND directory_access.valid_until_ms<=?) THEN ? ELSE directory_access.revoked_ms END
 WHERE directory_access.checked_ms < excluded.checked_ms OR (directory_access.checked_ms=excluded.checked_ms AND excluded.valid_until_ms=0)
 RETURNING checked_ms,valid_until_ms,revoked_ms`), id, checked, until, revoked, now, now).Scan(&v.Checked, &v.Until, &v.Revoked)
	if errors.Is(err, sql.ErrNoRows) {
		tx.Rollback()
		return s.DirectoryState(ctx, id)
	}
	if err != nil {
		return v, err
	}
	if v.Until == 0 || v.Revoked == now {
		if err = s.revokeDirectoryUsers(ctx, tx, []any{id}); err != nil {
			return v, err
		}
	}
	return v, tx.Commit()
}

func (s *Store) revokeDirectoryUsers(ctx context.Context, tx *sql.Tx, ids []any) error {
	if len(ids) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	for _, table := range []string{"oauth_tokens", "mfa_challenges", "webauthn_sessions"} {
		if _, err := tx.ExecContext(ctx, s.rebind("DELETE FROM "+table+" WHERE user_id IN ("+placeholders+")"), ids...); err != nil {
			return err
		}
	}
	return nil
}

// Expiry is independent of the LDAP connection. Keep transactions small during a site outage.
func (s *Store) ExpireDirectoryStates(ctx context.Context) error {
	for {
		n, err := s.expireDirectoryBatch(ctx)
		if err != nil || n < 256 {
			return err
		}
	}
}

func (s *Store) expireDirectoryBatch(ctx context.Context) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	rows, err := tx.QueryContext(ctx, s.rebind(`UPDATE directory_access SET checked_ms=?,valid_until_ms=0,revoked_ms=?
 WHERE valid_until_ms>0 AND valid_until_ms<=? AND user_id IN
 (SELECT user_id FROM directory_access WHERE valid_until_ms>0 AND valid_until_ms<=? ORDER BY user_id LIMIT 256)
 RETURNING user_id`), now, now, now, now)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var ids []any
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return 0, err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		return 0, err
	}
	if err = s.revokeDirectoryUsers(ctx, tx, ids); err != nil {
		return 0, err
	}
	return len(ids), tx.Commit()
}
