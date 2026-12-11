// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

var (
	ErrMAPIFolderChildren = errors.New("MAPI folder contains child folders")
	ErrMAPIFolderMessages = errors.New("MAPI folder contains messages")
)

func (s *Store) CreateMAPIReplicaMailbox(ctx context.Context, mailbox *Mailbox, parent, revision string, folder uint64, properties map[uint32][]byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.insertMAPIMailbox(ctx, tx, mailbox, parent); err != nil {
		return err
	}
	if err := s.recordMAPIReplicaTx(ctx, tx, mailbox.ID, revision); err != nil {
		return err
	}
	if err := s.setMAPIFolderPropertiesTx(ctx, tx, mailbox.UserID, folder, properties); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) insertMAPIMailbox(ctx context.Context, tx *sql.Tx, mailbox *Mailbox, parent string) error {
	if err := s.checkMAPIFolderParent(ctx, tx, mailbox.UserID, parent); err != nil {
		return err
	}
	now := time.Now().UTC()
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO mailboxes(id,user_id,name,path,uidnext,uidvalidity,created_at)
		VALUES(?,?,?,?,1,?,?)`), mailbox.ID, mailbox.UserID, mailbox.Name, mailbox.Path, now.Unix(), now)
	return mapErr(err)
}

func (s *Store) checkMAPIFolderParent(ctx context.Context, tx *sql.Tx, owner, parent string) error {
	if parent == "" {
		return nil
	}
	query := `SELECT id FROM mailboxes WHERE user_id=? AND name=?`
	if s.dialect == DialectPostgres {
		query += " FOR KEY SHARE"
	}
	var id string
	return mapErr(tx.QueryRowContext(ctx, s.rebind(query), owner, parent).Scan(&id))
}

type MAPIMailboxRename struct {
	User, ID, OldName, Name, Parent, DiskPath string
	OldRelativePath, RelativePath             string
	SyncVersionID, Revision                   string
	Folder                                    uint64
	Properties                                map[uint32][]byte
}

func (s *Store) UpdateMAPIHierarchyProperties(ctx context.Context, user string, folder uint64, versionID, revision string, properties map[uint32][]byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.recordMAPISyncImportTx(ctx, tx, versionID, revision); err != nil {
		return err
	}
	if err := s.setMAPIFolderPropertiesTx(ctx, tx, user, folder, properties); err != nil {
		return err
	}
	return tx.Commit()
}

// RenameMAPIMailboxTree commits the subtree's metadata and all file references
// together. Files of messages moved out of the subtree can still live under
// its Maildir. If the SQL transaction fails, revert the physical rename.
func (s *Store) RenameMAPIMailboxTree(ctx context.Context, move MAPIMailboxRename, rename func() error, undo func() error) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.lockMAPIMailbox(ctx, tx, move.User, move.ID, move.OldName); err != nil {
		return err
	}
	if err := s.checkMAPIFolderParent(ctx, tx, move.User, move.Parent); err != nil {
		return err
	}
	branch := move.OldName + "/"
	_, err = tx.ExecContext(ctx, s.rebind(`UPDATE mailboxes SET
		name=? || substr(name,length(?)+1), path=? || substr(name,length(?)+1)
		WHERE user_id=? AND (name=? OR substr(name,1,length(?))=?)`),
		move.Name, move.OldName, move.DiskPath, move.OldName, move.User, move.OldName, branch, branch)
	if err != nil {
		return mapErr(err)
	}
	for _, paths := range [][2]string{{move.OldRelativePath, move.RelativePath}, {
		strings.TrimSuffix(move.DiskPath, move.Name) + move.OldName, move.DiskPath,
	}} {
		old, newPath := paths[0]+"/", paths[1]+"/"
		_, err = tx.ExecContext(ctx, s.rebind(`UPDATE messages SET file_path=? || substr(file_path,length(?)+1)
			WHERE mailbox_id IN (SELECT id FROM mailboxes WHERE user_id=?)
			AND substr(file_path,1,length(?))=?`), newPath, old, move.User, old, old)
		if err != nil {
			return err
		}
	}
	if err := s.recordMAPISyncImportTx(ctx, tx, move.SyncVersionID, move.Revision); err != nil {
		return err
	}
	if err := s.setMAPIFolderPropertiesTx(ctx, tx, move.User, move.Folder, move.Properties); err != nil {
		return err
	}
	if err := rename(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return errors.Join(err, undo())
	}
	return nil
}

func (s *Store) lockMAPIMailbox(ctx context.Context, tx *sql.Tx, owner, id, expectedName string) error {
	if s.dialect == DialectPostgres {
		var locked string
		err := tx.QueryRowContext(ctx, s.rebind(`SELECT id FROM mailboxes
			WHERE id=? AND user_id=? AND name=? FOR UPDATE`), id, owner, expectedName).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMessageChanged
		}
		return err
	}
	result, err := tx.ExecContext(ctx, s.rebind(`UPDATE mailboxes SET uidnext=uidnext
		WHERE id=? AND user_id=? AND name=?`), id, owner, expectedName)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrMessageChanged
	}
	return nil
}

type MAPIEmptyMailbox struct{ ID, Name string }

func (s *Store) DeleteMAPIEmptyMailboxes(ctx context.Context, owner string, mailboxes []MAPIEmptyMailbox) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	slices.SortFunc(mailboxes, func(left, right MAPIEmptyMailbox) int { return strings.Compare(left.ID, right.ID) })
	for _, mailbox := range mailboxes {
		id, name := mailbox.ID, mailbox.Name
		if err := s.lockMAPIMailbox(ctx, tx, owner, id, name); err != nil {
			return err
		}
		prefix := name + "/"
		var children, messages bool
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT
			EXISTS (SELECT 1 FROM mailboxes WHERE user_id=? AND substr(name,1,length(?))=?),
			EXISTS (SELECT 1 FROM messages WHERE mailbox_id=?)`), owner, prefix, prefix, id).Scan(&children, &messages); err != nil {
			return err
		}
		if children {
			return ErrMAPIFolderChildren
		}
		if messages {
			return ErrMAPIFolderMessages
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE mapi_replica_objects SET active=FALSE
			WHERE user_id=? AND native_id=? AND kind='folder' AND active`), owner, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM mailboxes WHERE id=? AND user_id=?`), id, owner); err != nil {
			return err
		}
	}
	return tx.Commit()
}
