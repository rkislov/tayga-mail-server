package storage

import (
	"context"
	"database/sql"
	"errors"
)

var ErrImportLease = errors.New("import lease expired, cancelled or replaced")
var ErrImportReceipt = errors.New("source UID already committed")

func (s *Store) HasIMAPImportReceipt(ctx context.Context, job, key string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT 1 FROM migration_imap_receipts WHERE job_id=? AND remote_key=?`), job, key).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// CommitIMAPImport records the source UID, message and durable counters in a
// single transaction. A nil message records an intentional duplicate skip.
// Receipts survive deletion of the imported message so recovery cannot revive it.
func (s *Store) CommitIMAPImport(ctx context.Context, msg *Message, job, token, key string) error {
	if token == "" || key == "" {
		return ErrImportLease
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	clock := s.learningClock()
	q := `SELECT user_id FROM migration_jobs WHERE id=? AND kind='imap' AND status='running' AND lease_token=? AND lease_until>` + clock
	if s.dialect == DialectPostgres {
		q += ` FOR UPDATE`
	}
	var owner string
	if err = tx.QueryRowContext(ctx, s.rebind(q), job, token).Scan(&owner); errors.Is(err, sql.ErrNoRows) {
		return ErrImportLease
	} else if err != nil {
		return err
	}
	if msg != nil {
		var user string
		if err = tx.QueryRowContext(ctx, s.rebind(`SELECT user_id FROM mailboxes WHERE id=?`), msg.MailboxID).Scan(&user); err != nil {
			return err
		}
		if user != owner {
			return ErrImportLease
		}
	}
	disposition, column := "skipped", "skipped"
	if msg != nil {
		disposition, column = "copied", "copied"
	}
	result, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO migration_imap_receipts(job_id,remote_key,disposition) VALUES(?,?,?) ON CONFLICT(job_id,remote_key) DO NOTHING`), job, key, disposition)
	if err != nil {
		return err
	}
	if n, e := result.RowsAffected(); e != nil {
		return e
	} else if n != 1 {
		return ErrImportReceipt
	}
	if msg != nil {
		if _, err = s.insertMessageTx(ctx, tx, msg, ""); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, s.rebind(`UPDATE migration_jobs SET `+column+`=`+column+`+1 WHERE id=? AND lease_token=?`), job, token)
	if err != nil {
		return err
	}
	return tx.Commit()
}
