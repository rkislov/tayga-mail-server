// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"database/sql"
	"strings"
)

type MAPISyncObserved struct {
	ID, Revision string
	Counter      uint64
	Lineage      []byte
}

func (s *Store) MAPISyncObserved(ctx context.Context, userID, scope string, key uint64) (MAPISyncObserved, error) {
	var v MAPISyncObserved
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT object_id,revision,content_counter,lineage FROM mapi_sync_versions
		WHERE user_id=? AND scope=? AND object_key=?`), userID, scope, key).Scan(&v.ID, &v.Revision, &v.Counter, &v.Lineage)
	return v, mapErr(err)
}

func (s *Store) MAPISyncLineages(ctx context.Context, userID, scope string) (map[string][]byte, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT object_id,lineage FROM mapi_sync_versions
		WHERE user_id=? AND scope=? AND length(lineage)>0`), userID, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string][]byte)
	for rows.Next() {
		var id string
		var lineage []byte
		if err := rows.Scan(&id, &lineage); err != nil {
			return nil, err
		}
		result[id] = lineage
	}
	return result, rows.Err()
}

type mapiSyncImportKey struct{}

type mapiSyncImport struct {
	user, scope string
	before      MAPISyncObserved
	lineage     []byte
}

// WithMAPISyncImport makes the acknowledgement part of the native object
// transaction. A lost response can be retried by change key.
func WithMAPISyncImport(ctx context.Context, userID, scope string, before MAPISyncObserved, lineage []byte) context.Context {
	return context.WithValue(ctx, mapiSyncImportKey{}, mapiSyncImport{userID, scope, before, lineage})
}

func (s *Store) recordMAPISyncImportTx(ctx context.Context, tx *sql.Tx, id, revision string) error {
	receipt, ok := ctx.Value(mapiSyncImportKey{}).(mapiSyncImport)
	if !ok {
		return nil
	}
	if receipt.before.ID != id {
		return ErrMessageChanged
	}
	var counter uint64
	if err := tx.QueryRowContext(ctx, s.rebind(`UPDATE mapi_sync_counters SET last_counter=last_counter+1
		WHERE user_id=? AND last_counter<281474976710655 RETURNING last_counter`), receipt.user).Scan(&counter); err != nil {
		return mapErr(err)
	}
	result, err := tx.ExecContext(ctx, s.rebind(`UPDATE mapi_sync_versions SET revision=?,content_counter=?,lineage=?
		WHERE user_id=? AND scope=? AND object_id=? AND content_counter=?`), revision, counter, receipt.lineage,
		receipt.user, receipt.scope, id, receipt.before.Counter)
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

// DeleteMAPIMessages applies all checked deletions in the same transaction.
// Soft deletions leave the file under IMAP's standard \Deleted flag.
func (s *Store) DeleteMAPIMessages(ctx context.Context, actor, mailbox string, before []*Message, hard bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	need := "t"
	if hard {
		need = "te"
	}
	if err := s.checkMAPIMailAccessTx(ctx, tx, mailbox, "", need); err != nil {
		return err
	}
	deleted := make(map[string]bool, len(before))
	for _, msg := range before {
		if deleted[msg.ID] {
			continue
		}
		deleted[msg.ID] = true
		var (
			q    = `DELETE FROM messages`
			args []any
		)
		if !hard {
			q = `UPDATE messages SET flags=?`
			args = append(args, NormalizeFlags(append(strings.Fields(msg.Flags), `\Deleted`)))
		}
		query := q + ` WHERE id=? AND mailbox_id=? AND file_path=? AND flags=?
			AND EXISTS (SELECT 1 FROM mailboxes WHERE id=? AND user_id=?)`
		args = append(args, msg.ID, mailbox, msg.FilePath, msg.Flags, mailbox, actor)
		result, err := tx.ExecContext(ctx, s.rebind(query), args...)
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
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if hard {
		for id := range deleted {
			_ = s.DeleteMessageSearch(ctx, id)
		}
	}
	return nil
}

func (s *Store) DeleteMAPIContact(ctx context.Context, contact *AddressObject) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM address_objects WHERE id=? AND addressbook_id=? AND etag=?`),
		contact.ID, contact.AddressBookID, contact.ETag)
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
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE addressbooks SET ctag=? WHERE id=?`), newCTag(), contact.AddressBookID); err != nil {
		return err
	}
	return tx.Commit()
}
