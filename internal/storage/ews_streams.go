// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"errors"
	"time"
)

var ErrEWSStreamLimit = errors.New("EWS stream subscription limit reached")

const ewsStreamTTL = 30 * time.Minute
const ewsStreamRevocationTTL = 7 * 24 * time.Hour

type EWSStreamCheckpoint struct {
	ID      string
	Version int64
	State   []byte
}

func (s *Store) CreateEWSStream(ctx context.Context, user, id string, state []byte) error {
	return s.createEWSStream(ctx, user, id, state, false)
}

// RestoreEWSStream renews an expired checkpoint of the same owner. If the
// checkpoint is gone, it installs the caller's restricted recovery snapshot.
func (s *Store) RestoreEWSStream(ctx context.Context, user, id string, fallbackState []byte) error {
	return s.createEWSStream(ctx, user, id, fallbackState, true)
}

func (s *Store) createEWSStream(ctx context.Context, user, id string, state []byte, restore bool) error {
	packed, err := packEWSStreamState(state)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Serialize admission on PostgreSQL so two creators cannot exceed the quota.
	// On SQLite the expiry DELETE obtains the write lock before counting rows.
	if s.dialect == DialectPostgres {
		if _, err := tx.ExecContext(ctx, `LOCK TABLE ews_streams IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
	}
	now := time.Now()
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM ews_streams WHERE expires_at <= ? AND id <> ?`), now.Unix(), id); err != nil {
		return err
	}
	query := `INSERT INTO ews_streams(id,user_id,expires_at,state)
		SELECT ?,?,?,? WHERE (SELECT COUNT(*) FROM ews_streams WHERE user_id = ? AND version >= 0 AND expires_at > ?) < 20
		AND (SELECT COUNT(*) FROM ews_streams WHERE version >= 0 AND expires_at > ?) < 2000`
	args := []any{id, user, now.Add(ewsStreamTTL).Unix(), packed, user, now.Unix(), now.Unix()}
	if restore {
		query += ` ON CONFLICT(id) DO UPDATE SET expires_at=excluded.expires_at
			WHERE ews_streams.user_id=excluded.user_id AND ews_streams.version >= 0 AND ews_streams.expires_at <= ?`
		args = append(args, now.Unix())
	}
	result, err := tx.ExecContext(ctx, s.rebind(query), args...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrEWSStreamLimit
	}
	return tx.Commit()
}

func (s *Store) ReadEWSStream(ctx context.Context, user, id string) (EWSStreamCheckpoint, error) {
	checkpoint := EWSStreamCheckpoint{ID: id}
	var packed []byte
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT version,state FROM ews_streams WHERE user_id=? AND id=? AND version >= 0 AND expires_at > ?`),
		user, id, time.Now().Unix()).Scan(&checkpoint.Version, &packed)
	if err != nil {
		return EWSStreamCheckpoint{}, mapErr(err)
	}
	checkpoint.State, err = unpackSyncBytes(packed)
	return checkpoint, err
}

// AdvanceEWSStreams checks all checkpoints before committing. A nil State
// renews the lease without rewriting its compressed snapshot.
func (s *Store) AdvanceEWSStreams(ctx context.Context, user string, checkpoints []EWSStreamCheckpoint) (bool, error) {
	packed := make([][]byte, len(checkpoints))
	for i, checkpoint := range checkpoints {
		if checkpoint.State != nil {
			var err error
			packed[i], err = packEWSStreamState(checkpoint.State)
			if err != nil {
				return false, err
			}
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	now := time.Now()
	expiry := now.Add(ewsStreamTTL).Unix()
	for i, checkpoint := range checkpoints {
		var args []any
		statement := `UPDATE ews_streams SET expires_at=?`
		if packed[i] != nil {
			statement += `,version=version+1,state=?`
			args = []any{expiry, packed[i]}
		} else {
			args = []any{expiry}
		}
		statement += ` WHERE user_id=? AND id=? AND version>=0 AND version=? AND expires_at > ?`
		result, err := tx.ExecContext(ctx, s.rebind(statement), append(args, user, checkpoint.ID, checkpoint.Version, now.Unix())...)
		if err != nil {
			return false, err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 0 {
			return false, err
		}
	}
	return true, tx.Commit()
}

func (s *Store) DeleteEWSStream(ctx context.Context, user, id string) error {
	// Keep a small tombstone so reconnecting with a recently revoked ID
	// cannot create another stream. The snapshot is released immediately.
	result, err := s.db.ExecContext(ctx, s.rebind(`UPDATE ews_streams SET version=-1, expires_at=?, state=?
		WHERE user_id=? AND id=? AND version>=0`), time.Now().Add(ewsStreamRevocationTTL).Unix(), []byte("revoked"), user, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

func packEWSStreamState(raw []byte) ([]byte, error) {
	if len(raw) > maxCompactState {
		return nil, ErrEWSStreamLimit
	}
	return gzipSyncBytes(raw)
}
