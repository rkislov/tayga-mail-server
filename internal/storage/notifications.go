package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const NotificationRetention = 256

type UserNotification struct {
	Sequence         int64
	EventID, Payload string
	CreatedAt        time.Time
}

// AppendUserNotification serializes each user's sequence allocation with its
// commit. A reader cannot skip a late commit with an earlier sequence number.
// The journal and browser-push outbox are committed together.
func (s *Store) AppendUserNotification(ctx context.Context, user string, event *UserNotification, pushPayload string) error {
	if user == "" || event.EventID == "" || len(event.Payload) > 65536 {
		return errors.New("invalid notification")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO notification_sequences(user_id,last_sequence) VALUES(?,0) ON CONFLICT(user_id) DO NOTHING`), user); err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, s.rebind(`UPDATE notification_sequences SET last_sequence=last_sequence+1 WHERE user_id=? RETURNING last_sequence`), user).Scan(&event.Sequence); err != nil {
		return err
	}
	var existing int64
	err = tx.QueryRowContext(ctx, s.rebind(`SELECT sequence FROM user_notifications WHERE user_id=? AND event_id=?`), user, event.EventID).Scan(&existing)
	if err == nil {
		event.Sequence = existing
		return nil
	} // rollback also undoes the sequence increment
	if err != sql.ErrNoRows {
		return err
	}
	event.CreatedAt = event.CreatedAt.UTC()
	if _, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO user_notifications(user_id,sequence,event_id,payload,created_at) VALUES(?,?,?,?,?)`), user, event.Sequence, event.EventID, event.Payload, event.CreatedAt); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, s.rebind(`DELETE FROM user_notifications WHERE user_id=? AND sequence<=?`), user, event.Sequence-NotificationRetention); err != nil {
		return err
	}
	if pushPayload != "" {
		if _, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO webpush_jobs(id,endpoint,payload,next_attempt) SELECT ? || endpoint,endpoint,?,? FROM webpush_subscriptions WHERE user_id=? AND (SELECT COUNT(*) FROM webpush_jobs)<10000 ON CONFLICT(id) DO NOTHING`), event.EventID, pushPayload, time.Now().Unix(), user); err != nil {
			return err
		}
	}
	if s.dialect == DialectPostgres {
		if _, err = tx.ExecContext(ctx, `SELECT pg_notify('tayga_notifications',current_schema() || E'\t' || $1)`, user); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListUserNotifications returns oldest first. after<0 selects recent history.
func (s *Store) ListUserNotifications(ctx context.Context, user string, after int64, limit int) ([]UserNotification, error) {
	if limit < 1 || limit > NotificationRetention {
		limit = NotificationRetention
	}
	q := `SELECT sequence,event_id,payload,created_at FROM user_notifications WHERE user_id=? AND sequence>? ORDER BY sequence LIMIT ?`
	args := []any{user, after, limit}
	if after < 0 {
		q = `SELECT sequence,event_id,payload,created_at FROM (SELECT sequence,event_id,payload,created_at FROM user_notifications WHERE user_id=? ORDER BY sequence DESC LIMIT ?) recent ORDER BY sequence`
		args = []any{user, limit}
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserNotification{}
	for rows.Next() {
		var e UserNotification
		if err = rows.Scan(&e.Sequence, &e.EventID, &e.Payload, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
