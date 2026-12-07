// SPDX-License-Identifier: Apache-2.0
package storage

import "context"

// ReplaceDraftRevision switches the metadata and file together. Existing
// readers can hold the old message while the writer prepares the new file.
func (s *Store) ReplaceDraftRevision(ctx context.Context, before, after *Message, revision string) error {
	if !HasFlag(before.Flags, `\Draft`) {
		return ErrMessageChanged
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, s.rebind(`UPDATE messages
		SET file_path=?, size=?, message_id=?, subject=?, from_addr=?, to_addr=?, date_hdr=?
		WHERE id=? AND mailbox_id=? AND file_path=? AND flags=? AND archived=0`),
		after.FilePath, after.Size, after.MessageID, after.Subject, after.FromAddr, after.ToAddr, after.DateHdr,
		before.ID, before.MailboxID, before.FilePath, before.Flags)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrMessageChanged
	}
	if err := s.recordMAPISyncImportTx(ctx, tx, after.ID, revision); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteDraftRevision removes only the version handed off for delivery. If a
// client has since moved or edited it, the newer copy remains available.
func (s *Store) DeleteDraftRevision(ctx context.Context, draft *Message) error {
	if !HasFlag(draft.Flags, `\Draft`) {
		return ErrMessageChanged
	}
	result, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM messages
		WHERE id=? AND mailbox_id=? AND file_path=? AND flags=? AND archived=0`), draft.ID, draft.MailboxID, draft.FilePath, draft.Flags)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrMessageChanged
	}
	_ = s.DeleteMessageSearch(ctx, draft.ID)
	return nil
}
