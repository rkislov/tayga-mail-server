// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"errors"
	"time"
)

var ErrEWSStreamLimit = errors.New("EWS stream subscription limit reached")

const ewsStreamTTL = 30 * time.Minute

type EWSStreamCheckpoint struct {
	ID      string
	Version int64
	State   []byte
}

func (s *Store) CreateEWSStream(ctx context.Context, user, id string, state []byte) error {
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
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM ews_streams WHERE expires_at <= ?`), now.Unix()); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO ews_streams(id,user_id,expires_at,state)
		SELECT ?,?,?,? WHERE (SELECT COUNT(*) FROM ews_streams WHERE user_id = ?) < 20
		AND (SELECT COUNT(*) FROM ews_streams) < 2000`), id, user, now.Add(ewsStreamTTL).Unix(), packed, user)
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
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT version,state FROM ews_streams WHERE user_id=? AND id=? AND expires_at > ?`),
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
		statement += ` WHERE user_id=? AND id=? AND version=? AND expires_at > ?`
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
	result, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM ews_streams WHERE user_id=? AND id=?`), user, id)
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
