// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"database/sql"
	"maps"
	"slices"
)

func (s *Store) MAPIFolderProperty(ctx context.Context, user string, folder uint64, tag uint32) ([]byte, error) {
	var value []byte
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT value FROM mapi_folder_properties
		WHERE user_id = ? AND folder_id = ? AND property_tag = ?`), user, int64(folder), int64(tag)).Scan(&value)
	return value, mapErr(err)
}

func (s *Store) SetMAPIFolderProperties(ctx context.Context, user string, folder uint64, properties map[uint32][]byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.setMAPIFolderPropertiesTx(ctx, tx, user, folder, properties); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) setMAPIFolderPropertiesTx(ctx context.Context, tx *sql.Tx, user string, folder uint64, properties map[uint32][]byte) error {
	query := s.rebind(`INSERT INTO mapi_folder_properties (user_id, folder_id, property_tag, value)
		VALUES (?, ?, ?, ?) ON CONFLICT (user_id, folder_id, property_tag)
		DO UPDATE SET value = excluded.value`)
	for _, tag := range slices.Sorted(maps.Keys(properties)) {
		if _, err := tx.ExecContext(ctx, query, user, int64(folder), int64(tag), properties[tag]); err != nil {
			return err
		}
	}
	return nil
}
