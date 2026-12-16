package storage

import (
	"context"
	"errors"
	"time"
)

var ErrOutlookAppExists = errors.New("Outlook app already installed")
var ErrOutlookAppLimit = errors.New("Outlook app limit reached")

type OutlookApp struct {
	ID        string
	Manifest  []byte
	Enabled   bool
	CreatedAt time.Time
}

func (s *Store) GetOutlookApp(ctx context.Context, userID, id string) (*OutlookApp, error) {
	var a OutlookApp
	var enabled any
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT app_id,manifest,enabled,created_at FROM outlook_apps WHERE user_id=? AND app_id=?`), userID, id).Scan(&a.ID, &a.Manifest, &enabled, &a.CreatedAt)
	if err != nil {
		return nil, mapErr(err)
	}
	a.Enabled = asBool(enabled)
	return &a, nil
}

func (s *Store) ListOutlookApps(ctx context.Context, userID string) ([]OutlookApp, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT app_id,manifest,enabled,created_at FROM outlook_apps WHERE user_id=? ORDER BY app_id`), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OutlookApp{}
	for rows.Next() {
		var a OutlookApp
		var enabled any
		if err = rows.Scan(&a.ID, &a.Manifest, &enabled, &a.CreatedAt); err != nil {
			return nil, err
		}
		a.Enabled = asBool(enabled)
		out = append(out, a)
	}
	return out, rows.Err()
}
func (s *Store) InstallOutlookApp(ctx context.Context, userID, id string, manifest []byte) error {
	if len(manifest) == 0 || len(manifest) > 256<<10 {
		return ErrUnauthorized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := `SELECT id FROM users WHERE id=? AND enabled=TRUE`
	if s.dialect == DialectPostgres {
		q += ` FOR UPDATE`
	}
	var owner string
	if err = tx.QueryRowContext(ctx, s.rebind(q), userID).Scan(&owner); err != nil {
		return mapErr(err)
	}
	var count int
	if err = tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM outlook_apps WHERE user_id=? AND app_id=?`), userID, id).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return ErrOutlookAppExists
	}
	if err = tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM outlook_apps WHERE user_id=?`), userID).Scan(&count); err != nil {
		return err
	}
	if count >= 64 {
		return ErrOutlookAppLimit
	}
	result, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO outlook_apps(user_id,app_id,manifest,enabled,created_at) VALUES(?,?,?,TRUE,?) ON CONFLICT(user_id,app_id) DO NOTHING`), userID, id, manifest, time.Now().UTC())
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrOutlookAppExists
	}
	return tx.Commit()
}
func (s *Store) DisableOutlookApp(ctx context.Context, userID, id string) error {
	result, err := s.db.ExecContext(ctx, s.rebind(`UPDATE outlook_apps SET enabled=FALSE WHERE user_id=? AND app_id=?`), userID, id)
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
	return nil
}
func (s *Store) UninstallOutlookApp(ctx context.Context, userID, id string) error {
	return s.uninstallOutlookApp(ctx, userID, id, nil)
}

// A concurrent EWS uninstall and reinstall must not let a profile action
// remove a different add-in reusing the same ID.
func (s *Store) UninstallMatchingOutlookApp(ctx context.Context, userID, id string, manifest []byte) error {
	if len(manifest) == 0 {
		return ErrNotFound
	}
	return s.uninstallOutlookApp(ctx, userID, id, manifest)
}

func (s *Store) uninstallOutlookApp(ctx context.Context, userID, id string, manifest []byte) error {
	q, args := `DELETE FROM outlook_apps WHERE user_id=? AND app_id=?`, []any{userID, id}
	if manifest != nil {
		q += ` AND manifest=?`
		args = append(args, manifest)
	}
	result, err := s.db.ExecContext(ctx, s.rebind(q), args...)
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
	return nil
}
