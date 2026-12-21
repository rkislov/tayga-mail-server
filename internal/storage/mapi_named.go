// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
)

// MAPINames stores PropertyName wire values, including their property set.
// Different owners can assign different IDs to the same name.
func (s *Store) MAPINames(ctx context.Context, user string) (map[uint16][]byte, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind("SELECT prop_id, name FROM mapi_named_properties WHERE user_id=?"), user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := map[uint16][]byte{}
	for rows.Next() {
		var id uint16
		var name []byte
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		if len(name) < 18 || len(name) > 272 {
			return nil, errors.New("invalid MAPI name size")
		}
		names[id] = name
	}
	return names, rows.Err()
}

// Commit only after the entire Execute request and reply size were validated.
// A concurrent session may have allocated the same slot. Never acknowledge a
// stale mapping, even if a different server won the race.
func (s *Store) RegisterMAPINames(ctx context.Context, user string, names map[uint16][]byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range slices.Sorted(maps.Keys(names)) {
		name := names[id]
		if len(name) < 18 || len(name) > 272 {
			return ErrUnauthorized
		}
		res, err := tx.ExecContext(ctx, s.rebind("INSERT INTO mapi_named_properties(user_id,prop_id,name) VALUES(?,?,?) ON CONFLICT DO NOTHING"), user, id, name)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			var existing []byte
			if err := tx.QueryRowContext(ctx, s.rebind("SELECT name FROM mapi_named_properties WHERE user_id=? AND prop_id=?"), user, id).Scan(&existing); err != nil {
				return err
			}
			if !bytes.Equal(existing, name) {
				return ErrMessageChanged
			}
		}
	}
	return tx.Commit()
}
