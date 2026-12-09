// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"errors"
	"time"
)

const SnoozedMailbox = "Scheduled"

func (s *Store) SnoozeMail(ctx context.Context, user, message, folder string, until time.Time) error {
	tx, err := s.beginJobWrite(ctx, "mail_snoozes")
	if err != nil {
		return err
	}
	defer tx.Rollback()
	msg, err := s.messageForMove(ctx, tx, message)
	if err != nil {
		return err
	}
	var name string
	err = tx.QueryRowContext(ctx, s.rebind("SELECT name FROM mailboxes WHERE id=? AND user_id=?"), msg.MailboxID, user).Scan(&name)
	if err != nil {
		return mapErr(err)
	}
	if (name != "INBOX" && (name != SnoozedMailbox || msg.MailboxID != folder)) || HasFlag(msg.Flags, "\\Deleted") {
		return ErrUnauthorized
	}
	var owner string
	err = tx.QueryRowContext(ctx, s.rebind("SELECT user_id FROM mailboxes WHERE id=? AND name=?"), folder, SnoozedMailbox).Scan(&owner)
	if err != nil {
		return mapErr(err)
	}
	if owner != user {
		return ErrUnauthorized
	}
	if err := s.moveMessageToMailbox(ctx, tx, msg, folder); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, s.rebind("INSERT INTO mail_snoozes(message_id,user_id,mailbox_id,uid,wake_at) VALUES(?,?,?,?,?) ON CONFLICT(message_id) DO UPDATE SET mailbox_id=excluded.mailbox_id,uid=excluded.uid,wake_at=excluded.wake_at"), message, user, folder, msg.UID, until.UnixMilli())
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SnoozedUntil(ctx context.Context, user, message, folder string) (time.Time, error) {
	var wake int64
	if err := s.db.QueryRowContext(ctx, s.rebind("SELECT s.wake_at FROM mail_snoozes s JOIN messages m ON m.id=s.message_id AND m.mailbox_id=s.mailbox_id AND m.uid=s.uid WHERE s.user_id=? AND s.message_id=? AND s.mailbox_id=?"), user, message, folder).Scan(&wake); err != nil {
		return time.Time{}, mapErr(err)
	}
	return time.UnixMilli(wake).UTC(), nil
}

func (s *Store) WakeSnoozedMail(ctx context.Context, user, message string) error {
	_, err := s.wakeMail(ctx, user, message, false)
	return err
}

func (s *Store) WakeDueMail(ctx context.Context, limit int) ([]WokenMail, error) {
	q := "SELECT user_id,message_id FROM mail_snoozes WHERE wake_at<=" + s.jobClock() + " ORDER BY wake_at,message_id LIMIT ?"
	rows, err := s.db.QueryContext(ctx, s.rebind(q), limit)
	if err != nil {
		return nil, err
	}
	var due []WokenMail
	for rows.Next() {
		var m WokenMail
		if err := rows.Scan(&m.UserID, &m.MessageID); err != nil {
			rows.Close()
			return nil, err
		}
		due = append(due, m)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}

	var moved []WokenMail
	var wakeErr error
	for _, m := range due {
		result, err := s.wakeMail(ctx, m.UserID, m.MessageID, true)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			wakeErr = errors.Join(wakeErr, err)
			continue
		}
		if result.MessageID != "" {
			moved = append(moved, result)
		}
	}
	return moved, wakeErr
}

func (s *Store) wakeMail(ctx context.Context, user, message string, dueOnly bool) (WokenMail, error) {
	tx, err := s.beginJobWrite(ctx, "mail_snoozes")
	if err != nil {
		return WokenMail{}, err
	}
	defer tx.Rollback()
	msg, err := s.messageForMove(ctx, tx, message)
	if err != nil {
		return WokenMail{}, err
	}
	q := "SELECT mailbox_id,uid FROM mail_snoozes WHERE user_id=? AND message_id=?"
	if dueOnly {
		q += " AND wake_at<=" + s.jobClock()
	}
	var storedFolder string
	var storedUID int64
	if err = tx.QueryRowContext(ctx, s.rebind(q), user, message).Scan(&storedFolder, &storedUID); err != nil {
		return WokenMail{}, mapErr(err)
	}
	var moved WokenMail
	if msg.MailboxID == storedFolder && msg.UID == storedUID && !HasFlag(msg.Flags, "\\Deleted") {
		var inbox string
		if err = tx.QueryRowContext(ctx, s.rebind("SELECT id FROM mailboxes WHERE user_id=? AND name='INBOX'"), user).Scan(&inbox); err != nil {
			return WokenMail{}, mapErr(err)
		}
		if err = s.moveMessageToMailbox(ctx, tx, msg, inbox); err != nil {
			return WokenMail{}, err
		}
		moved = WokenMail{UserID: user, MessageID: message, Subject: msg.Subject, From: msg.FromAddr}
	}
	_, err = tx.ExecContext(ctx, s.rebind("DELETE FROM mail_snoozes WHERE user_id=? AND message_id=?"), user, message)
	if err != nil {
		return WokenMail{}, err
	}
	return moved, tx.Commit()
}
