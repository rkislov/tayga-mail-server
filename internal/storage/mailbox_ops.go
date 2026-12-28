package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"time"
)

// SystemMailboxRole identifies reserved protocol names independently of UI language.
func SystemMailboxRole(name string) string {
	switch strings.ToLower(name) {
	case "inbox", "sent", "drafts", "trash", "junk", "archive":
		return strings.ToLower(name)
	}
	return ""
}

const msgCols = `id, mailbox_id, uid, size, flags, internal_date, file_path, message_id, subject, from_addr, to_addr, date_hdr, archived, created_at`

func (s *Store) scanMessage(row interface{ Scan(dest ...any) error }) (*Message, error) {
	m := &Message{}
	var archived int
	err := row.Scan(
		&m.ID, &m.MailboxID, &m.UID, &m.Size, &m.Flags, sqlTime{&m.InternalDate}, &m.FilePath, &m.MessageID,
		&m.Subject, &m.FromAddr, &m.ToAddr, &m.DateHdr, &archived, &m.CreatedAt,
	)
	if err != nil {
		return nil, mapErr(err)
	}
	m.Archived = archived != 0
	return m, nil
}

func (s *Store) ListMailboxes(ctx context.Context, userID string) ([]*Mailbox, error) {
	q := s.rebind(`SELECT id, user_id, name, path, uidnext, uidvalidity, created_at, ews_recovery_ns
		FROM mailboxes WHERE user_id = ? ORDER BY name`)
	rows, err := s.db.QueryContext(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Mailbox
	for rows.Next() {
		mb := &Mailbox{}
		if err := rows.Scan(&mb.ID, &mb.UserID, &mb.Name, &mb.Path, &mb.UIDNext, &mb.UIDValidity, &mb.CreatedAt, &mb.EWSRecoveryNS); err != nil {
			return nil, err
		}
		out = append(out, mb)
	}
	return out, rows.Err()
}

func (s *Store) CreateMailbox(ctx context.Context, userID, name, path string) (*Mailbox, error) {
	return s.EnsureMailbox(ctx, userID, name, path)
}

func (s *Store) DeleteMailbox(ctx context.Context, userID, name string) error {
	if SystemMailboxRole(name) != "" {
		return ErrUnauthorized
	}
	q := s.rebind(`DELETE FROM mailboxes WHERE user_id = ? AND name = ?`)
	res, err := s.db.ExecContext(ctx, q, userID, name)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) RenameMailbox(ctx context.Context, userID, oldName, newName, newPath string) error {
	if SystemMailboxRole(oldName) != "" || SystemMailboxRole(newName) != "" {
		return ErrUnauthorized
	}
	mb, err := s.GetMailbox(ctx, userID, oldName)
	if err != nil {
		return err
	}
	msgs, err := s.ListMessages(ctx, mb.ID)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, s.rebind(`UPDATE mailboxes SET name = ?, path = ? WHERE id = ?`), newName, newPath, mb.ID)
	if err != nil {
		return mapErr(err)
	}
	for _, m := range msgs {
		oldSegment := string(filepath.Separator) + "." + oldName + string(filepath.Separator)
		newSegment := string(filepath.Separator) + "." + newName + string(filepath.Separator)
		path := strings.Replace(m.FilePath, oldSegment, newSegment, 1)
		if _, err = tx.ExecContext(ctx, s.rebind(`UPDATE messages SET file_path = ? WHERE id = ?`), path, m.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) GetMessageByUID(ctx context.Context, mailboxID string, uid int64) (*Message, error) {
	q := s.rebind(`SELECT ` + msgCols + ` FROM messages WHERE mailbox_id = ? AND uid = ?`)
	return s.scanMessage(s.db.QueryRowContext(ctx, q, mailboxID, uid))
}

func (s *Store) MessageExistsByMessageID(ctx context.Context, mailboxID, messageID string, size int64) (bool, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return false, nil
	}
	q := s.rebind(`SELECT 1 FROM messages WHERE mailbox_id = ? AND message_id = ? AND size = ? LIMIT 1`)
	var one int
	err := s.db.QueryRowContext(ctx, q, mailboxID, messageID, size).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) ListMessages(ctx context.Context, mailboxID string) ([]*Message, error) {
	q := s.rebind(`SELECT ` + msgCols + ` FROM messages WHERE mailbox_id = ? ORDER BY uid`)
	rows, err := s.db.QueryContext(ctx, q, mailboxID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Message
	for rows.Next() {
		m, err := s.scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) UpdateMessageFlags(ctx context.Context, messageID, flags string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE messages SET flags=? WHERE id=?`), flags, messageID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if err = s.syncMessageTask(ctx, tx, messageID, flags); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) UpdateMessagePath(ctx context.Context, messageID, filePath string) error {
	q := s.rebind(`UPDATE messages SET file_path = ? WHERE id = ?`)
	res, err := s.db.ExecContext(ctx, q, filePath, messageID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateMessageArchiveMeta sets path/size/archived and denormalized headers after archive/unarchive.
func (s *Store) UpdateMessageArchiveMeta(ctx context.Context, messageID, filePath string, size int64, archived bool, subject, fromAddr, toAddr, dateHdr string) error {
	arch := 0
	if archived {
		arch = 1
	}
	q := s.rebind(`UPDATE messages SET file_path = ?, size = ?, archived = ?, subject = ?, from_addr = ?, to_addr = ?, date_hdr = ? WHERE id = ?`)
	res, err := s.db.ExecContext(ctx, q, filePath, size, arch, subject, fromAddr, toAddr, dateHdr, messageID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateMessageHeaders fills denormalized header columns.
func (s *Store) UpdateMessageHeaders(ctx context.Context, messageID, subject, fromAddr, toAddr, dateHdr string) error {
	q := s.rebind(`UPDATE messages SET subject = ?, from_addr = ?, to_addr = ?, date_hdr = ? WHERE id = ?`)
	_, err := s.db.ExecContext(ctx, q, subject, fromAddr, toAddr, dateHdr, messageID)
	return err
}

// MoveMessage assigns a new UID in dstMailboxID and updates mailbox_id (FlowSync MoveItems).
func (s *Store) MoveMessage(ctx context.Context, messageID, dstMailboxID string, actor ...string) (*Message, error) {
	return s.moveMessage(ctx, messageID, dstMailboxID, nil, "", 0, false, actor...)
}

// MoveMessageContent commits the folder, UID and newly written content together.
// The caller keeps the original file until commit and discards the new file on
// failure. A concurrent move/path change must not be overwritten by stale data.
func (s *Store) MoveMessageContent(ctx context.Context, before *Message, dstMailboxID, filePath string, size int64, archived bool) (*Message, error) {
	return s.moveMessage(ctx, before.ID, dstMailboxID, before, filePath, size, archived)
}

func (s *Store) moveMessage(ctx context.Context, messageID, dstMailboxID string, before *Message, filePath string, size int64, archived bool, actor ...string) (*Message, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if before != nil {
		if err := s.checkMAPIMailAccessTx(ctx, tx, before.MailboxID, dstMailboxID, "te"); err != nil {
			return nil, err
		}
	}
	msg, err := s.messageForMove(ctx, tx, messageID)
	if err != nil {
		return nil, err
	}
	if len(actor) > 0 {
		if err = s.mailboxRightTx(ctx, tx, actor[0], msg.MailboxID, "t"); err != nil {
			return nil, err
		}
		if err = s.mailboxRightTx(ctx, tx, actor[0], dstMailboxID, "i"); err != nil {
			return nil, err
		}
	}
	if before != nil && (msg.FilePath != before.FilePath || msg.MailboxID != before.MailboxID) {
		return nil, ErrMessageChanged
	}
	if receipt, importing := ctx.Value(mapiReplicaImportContext{}).(MAPIReplicaImport); importing {
		if before == nil || MAPIMessageRevision(msg) != MAPIMessageRevision(before) ||
			HasFlag(msg.Flags, `\Deleted`) || msg.ID != receipt.ID {
			return nil, ErrMessageChanged
		}
		lockOwners := `SELECT COUNT(*) FROM mailboxes WHERE user_id=? AND id IN (?,?)`
		var own int
		if err := tx.QueryRowContext(ctx, s.rebind(lockOwners), receipt.User, msg.MailboxID, dstMailboxID).Scan(&own); err != nil {
			return nil, err
		}
		if own != 2 {
			return nil, ErrUnauthorized
		}
	}
	if err := s.moveMessageToMailbox(ctx, tx, msg, dstMailboxID); err != nil {
		return nil, err
	}
	if before != nil {
		arch := 0
		if archived {
			arch = 1
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE messages SET file_path = ?, size = ?, archived = ? WHERE id = ?`), filePath, size, arch, messageID); err != nil {
			return nil, err
		}
		msg.FilePath, msg.Size, msg.Archived = filePath, size, archived
	}
	if receipt, importing := ctx.Value(mapiReplicaImportContext{}).(MAPIReplicaImport); importing {
		receipt.Read = HasFlag(msg.Flags, `\Seen`)
		if err := s.recordMAPIReplicaTx(WithMAPIReplicaImport(ctx, receipt), tx, msg.ID, MAPIMessageRevision(msg)); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return msg, nil
}

func (s *Store) messageForMove(ctx context.Context, tx *sql.Tx, messageID string) (*Message, error) {
	query := `SELECT ` + msgCols + ` FROM messages WHERE id = ?`
	if s.dialect == DialectPostgres {
		query += ` FOR UPDATE`
	}
	return s.scanMessage(tx.QueryRowContext(ctx, s.rebind(query), messageID))
}

func (s *Store) moveMessageToMailbox(ctx context.Context, tx *sql.Tx, msg *Message, dstMailboxID string) error {
	if msg.MailboxID != dstMailboxID {
		var uid int64
		lockQ := `SELECT uidnext FROM mailboxes WHERE id = ?`
		if s.dialect == DialectPostgres {
			lockQ += ` FOR UPDATE`
		}
		if err := tx.QueryRowContext(ctx, s.rebind(lockQ), dstMailboxID).Scan(&uid); err != nil {
			return mapErr(err)
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE mailboxes SET uidnext = ? WHERE id = ?`), uid+1, dstMailboxID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE messages SET mailbox_id = ?, uid = ? WHERE id = ?`), dstMailboxID, uid, msg.ID); err != nil {
			return err
		}
		if err := s.queueSpamLearning(ctx, tx, msg.ID, msg.MailboxID, dstMailboxID); err != nil {
			return err
		}
		msg.MailboxID, msg.UID = dstMailboxID, uid
	}
	return nil
}

func (s *Store) DeleteMessage(ctx context.Context, messageID string) error {
	_ = s.DeleteMessageSearch(ctx, messageID)
	q := s.rebind(`DELETE FROM messages WHERE id = ?`)
	res, err := s.db.ExecContext(ctx, q, messageID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ExpungeMailbox(ctx context.Context, mailboxID string) ([]*Message, error) {
	msgs, err := s.ListMessages(ctx, mailboxID)
	if err != nil {
		return nil, err
	}
	var deleted []*Message
	for _, m := range msgs {
		if !HasFlag(m.Flags, `\Deleted`) {
			continue
		}
		q := s.rebind(`DELETE FROM messages WHERE id = ?`)
		if _, err := s.db.ExecContext(ctx, q, m.ID); err != nil {
			return deleted, err
		}
		deleted = append(deleted, m)
	}
	return deleted, nil
}

// HasFlag reports whether flags string contains an IMAP flag (case-insensitive).
func HasFlag(flags, want string) bool {
	want = strings.ToLower(want)
	for _, f := range strings.Fields(flags) {
		if strings.ToLower(f) == want {
			return true
		}
	}
	return false
}

// NormalizeFlags joins unique IMAP flags with spaces.
func NormalizeFlags(flags []string) string {
	seen := map[string]struct{}{}
	var out []string
	for _, f := range flags {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		key := strings.ToLower(f)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, f)
	}
	return strings.Join(out, " ")
}

// ParseFlags splits a flags string into a slice.
func ParseFlags(flags string) []string {
	return strings.Fields(flags)
}

// MessageIsRecent approximates IMAP \Recent for listing heuristics.
func MessageIsRecent(m *Message) bool {
	if m == nil {
		return false
	}
	if HasFlag(m.Flags, `\Seen`) {
		return false
	}
	return time.Since(m.InternalDate) < 24*time.Hour && strings.Contains(m.FilePath, "/new/")
}
