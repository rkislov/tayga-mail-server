// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type ScheduledMail struct {
	ID           string    `json:"id"`
	Subject      string    `json:"subject"`
	SendAt       time.Time `json:"send_at"`
	UserID       string    `json:"-"`
	Sender       string    `json:"sender"`
	SenderUserID string    `json:"-"`
	SenderMode   string    `json:"-"`
	MessageID    string    `json:"-"`
}

type ScheduledMailTarget struct {
	Address, UserID, Mailbox string
}

type WokenMail struct {
	UserID, MessageID, Subject, From string
}

func (s *Store) QueueScheduledMail(ctx context.Context, m ScheduledMail, targets []ScheduledMailTarget, raw []byte) (string, error) {
	if m.UserID == "" || m.Sender == "" || m.SenderUserID == "" || m.MessageID == "" || m.SendAt.IsZero() || len(targets) == 0 || len(raw) == 0 {
		return "", ErrUnauthorized
	}
	tx, err := s.beginJobWrite(ctx, "calendar_deliveries")
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	m.ID = NewID()
	var id string
	err = tx.QueryRowContext(ctx, s.rebind("INSERT INTO mail_send_schedules(id,user_id,sender,sender_user_id,sender_mode,subject,message_id,data,send_at) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(user_id,message_id) DO NOTHING RETURNING id"),
		m.ID, m.UserID, m.Sender, m.SenderUserID, m.SenderMode, m.Subject, m.MessageID, raw, m.SendAt.UnixMilli()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, s.rebind("SELECT id FROM mail_send_schedules WHERE user_id=? AND message_id=? AND send_at=?"), m.UserID, m.MessageID, m.SendAt.UnixMilli()).Scan(&id)
		return id, mapErr(err)
	}
	if err != nil {
		return "", err
	}
	for _, t := range targets {
		if t.Address == "" || (t.Mailbox != "INBOX" && (t.Mailbox != "Sent" || t.UserID == "")) {
			return "", ErrUnauthorized
		}
		_, err = tx.ExecContext(ctx, s.rebind("INSERT INTO calendar_deliveries(id,sender,recipient,recipient_user_id,subject,data,next_attempt,created_at,target_mailbox,mail_schedule_id) VALUES(?,?,?,?,?,?,?,?,?,?)"),
			NewID(), m.Sender, t.Address, t.UserID, m.Subject, []byte{}, m.SendAt.UnixMilli(), m.SendAt.UnixNano(), t.Mailbox, id)
		if err != nil {
			return "", err
		}
	}
	return id, tx.Commit()
}

const scheduledMailColumns = "id,user_id,sender,sender_user_id,sender_mode,subject,message_id,send_at"

func scanScheduledMail(row interface{ Scan(...any) error }) (ScheduledMail, error) {
	var m ScheduledMail
	var at int64
	err := row.Scan(&m.ID, &m.UserID, &m.Sender, &m.SenderUserID, &m.SenderMode, &m.Subject, &m.MessageID, &at)
	m.SendAt = time.UnixMilli(at).UTC()
	return m, mapErr(err)
}

func (s *Store) GetScheduledMail(ctx context.Context, id string) (ScheduledMail, error) {
	return scanScheduledMail(s.db.QueryRowContext(ctx, s.rebind("SELECT "+scheduledMailColumns+" FROM mail_send_schedules WHERE id=?"), id))
}

func (s *Store) ListScheduledMail(ctx context.Context, user string) ([]ScheduledMail, error) {
	q := "SELECT " + scheduledMailColumns + " FROM mail_send_schedules m WHERE user_id=? AND EXISTS (SELECT 1 FROM calendar_deliveries d WHERE d.mail_schedule_id=m.id AND d.state<>'done') ORDER BY send_at,id LIMIT 200"
	rows, err := s.db.QueryContext(ctx, s.rebind(q), user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ScheduledMail{}
	for rows.Next() {
		m, err := scanScheduledMail(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, m)
	}
	return result, rows.Err()
}

func (s *Store) CancelScheduledMail(ctx context.Context, user, id string) error {
	tx, err := s.beginJobWrite(ctx, "calendar_deliveries")
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Lock the same delivery rows as the worker. Cancellation can succeed only
	// before any part of the submission is handed off.
	lock := "SELECT state,CASE WHEN lease_until>" + s.jobClock() + " THEN 1 ELSE 0 END FROM calendar_deliveries WHERE mail_schedule_id=(SELECT id FROM mail_send_schedules WHERE id=? AND user_id=?)"
	if s.dialect == DialectPostgres {
		lock += " FOR UPDATE"
	}
	rows, err := tx.QueryContext(ctx, s.rebind(lock), id, user)
	if err != nil {
		return err
	}
	for rows.Next() {
		var state string
		var leased int
		if err := rows.Scan(&state, &leased); err != nil {
			rows.Close()
			return err
		}
		if state != "pending" || leased != 0 {
			rows.Close()
			return ErrJobLease
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, s.rebind("DELETE FROM mail_send_schedules WHERE user_id=? AND id=?"), user, id)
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
	return tx.Commit()
}
