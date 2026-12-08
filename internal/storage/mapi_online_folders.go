// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"strings"
)

type MAPIPrivateFolder struct {
	ID, Parent uint64
	Name       string
	Type       byte
}

func (s *Store) ListMAPIPrivateFolders(ctx context.Context, user string) ([]MAPIPrivateFolder, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT folder_id, parent_id, display_name, folder_type
		FROM mapi_private_folders WHERE user_id = ? ORDER BY folder_id`), user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var folders []MAPIPrivateFolder
	for rows.Next() {
		var folder MAPIPrivateFolder
		var id, parent int64
		if err := rows.Scan(&id, &parent, &folder.Name, &folder.Type); err != nil {
			return nil, err
		}
		folder.ID, folder.Parent = uint64(id), uint64(parent)
		folders = append(folders, folder)
	}
	return folders, rows.Err()
}

func (s *Store) CreateMAPIOnlineFolder(ctx context.Context, user string, folder MAPIPrivateFolder, mailbox *Mailbox, parentName string, comment []byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if mailbox != nil {
		if err := s.insertMAPIMailbox(ctx, tx, mailbox, parentName); err != nil {
			return err
		}
	} else {
		_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO mapi_private_folders
			(user_id, folder_id, parent_id, display_name, name_key, folder_type) VALUES (?, ?, ?, ?, ?, ?)`),
			user, int64(folder.ID), int64(folder.Parent), folder.Name, strings.ToLower(folder.Name), folder.Type)
		if err != nil {
			return mapErr(err)
		}
	}
	if len(comment) != 0 {
		const unicodeComment = 0x3004001f
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO mapi_folder_properties
			(user_id, folder_id, property_tag, value) VALUES (?, ?, ?, ?)`), user, int64(folder.ID), unicodeComment, comment); err != nil {
			return mapErr(err)
		}
	}
	return tx.Commit()
}
