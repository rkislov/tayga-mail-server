package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"strings"
	"time"
)

func (s *Store) EnqueueOutbound(ctx context.Context, item *OutboundItem) (*OutboundItem, error) {
	return s.enqueueOutbound(ctx, s.db, item)
}

func (s *Store) enqueueOutbound(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, item *OutboundItem) (*OutboundItem, error) {
	if item.ID == "" {
		item.ID = NewID()
	}
	now := time.Now().UTC()
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	item.UpdatedAt = now
	if item.NextAttempt.IsZero() {
		item.NextAttempt = now
	}
	if item.MaxAttempts <= 0 {
		item.MaxAttempts = 8
	}
	q := s.rebind(`INSERT INTO outbound_queue(
		id, envelope_from, envelope_to, message_id, data, attempts, max_attempts,
		next_attempt_at, last_error, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := db.ExecContext(ctx, q,
		item.ID, item.EnvelopeFrom, item.EnvelopeTo, item.MessageID, item.Data,
		item.Attempts, item.MaxAttempts, item.NextAttempt, item.LastError,
		item.CreatedAt, item.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return item, nil
}

// Claim each message with a unique, renewable lease. Scheduling and ownership
// are separate so a disconnected worker cannot acknowledge a successor's send.
func (s *Store) ClaimOutboundDue(ctx context.Context, limit int) ([]*OutboundItem, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	tx, err := s.beginJobWrite(ctx, "outbound_queue")
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := `SELECT id,envelope_from,envelope_to,message_id,data,attempts,max_attempts,next_attempt_at,last_error,created_at,updated_at,lease_until FROM outbound_queue WHERE next_attempt_at<=? AND lease_until<=` + s.jobClock() + ` ORDER BY next_attempt_at,id LIMIT ?`
	args := []any{time.Now().UTC(), limit}
	if s.dialect == DialectPostgres {
		q = strings.Replace(q, "next_attempt_at<=?", "next_attempt_at<=clock_timestamp()", 1)
		q += ` FOR UPDATE SKIP LOCKED`
		args = []any{limit}
	}
	rows, err := tx.QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return nil, err
	}
	items, err := scanOutboundRows(rows)
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		it.LeaseToken = NewID()
		err = tx.QueryRowContext(ctx, s.rebind(`UPDATE outbound_queue SET lease_token=?,lease_until=`+s.jobClock()+`+120000 WHERE id=? RETURNING lease_until`), it.LeaseToken, it.ID).Scan(&it.LeaseUntil)
		if err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Store) RenewOutboundLease(ctx context.Context, it *OutboundItem) error {
	return jobLeaseResult(s.db.ExecContext(ctx, s.rebind(`UPDATE outbound_queue SET lease_until=`+s.jobClock()+`+120000 WHERE id=? AND lease_token=? AND lease_token<>'' AND lease_until>`+s.jobClock()), it.ID, it.LeaseToken))
}
func (s *Store) AckOutbound(ctx context.Context, it *OutboundItem) error {
	return jobLeaseResult(s.db.ExecContext(ctx, s.rebind(`DELETE FROM outbound_queue WHERE id=? AND lease_token=? AND lease_token<>'' AND lease_until>`+s.jobClock()), it.ID, it.LeaseToken))
}
func (s *Store) RetryOutbound(ctx context.Context, it *OutboundItem, attempts int, next time.Time, cause string) error {
	return jobLeaseResult(s.db.ExecContext(ctx, s.rebind(`UPDATE outbound_queue SET attempts=?,next_attempt_at=?,last_error=?,updated_at=?,lease_token='',lease_until=0 WHERE id=? AND lease_token=? AND lease_token<>'' AND lease_until>`+s.jobClock()), attempts, next.UTC(), cause, time.Now().UTC(), it.ID, it.LeaseToken))
}

// OutboundDSNOrigin is written only by the durable SMTP failure handoff.
const OutboundDSNOrigin = `{"source":"outbound_dsn"}`

// FailOutbound atomically hands a local DSN to the mailbox owner's durable
// delivery queue and removes the failed send. Database errors retain the send.
func (s *Store) FailOutbound(ctx context.Context, it *OutboundItem, data []byte, sender string) error {
	tx, err := s.beginJobWrite(ctx, "outbound_queue")
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var from string
	q := `SELECT envelope_from FROM outbound_queue WHERE id=? AND lease_token=? AND lease_token<>'' AND lease_until>` + s.jobClock()
	if s.dialect == DialectPostgres {
		q += ` FOR UPDATE`
	}
	err = tx.QueryRowContext(ctx, s.rebind(q), it.ID, it.LeaseToken).Scan(&from)
	if err == sql.ErrNoRows {
		return ErrJobLease
	}
	if err != nil {
		return err
	}
	from = strings.TrimSpace(strings.Trim(from, "<>"))
	if from != "" {
		user, err := s.calendarRecipientTx(ctx, tx, from)
		if err != nil {
			return err
		}
		if user != "" {
			if len(data) == 0 {
				return fmt.Errorf("missing delivery status notification")
			}
			id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("outbound-dsn:"+it.ID)).String()
			now := time.Now().UTC()
			_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO calendar_deliveries(id,sender,recipient,recipient_user_id,subject,data,next_attempt,created_at,origin_json) VALUES(?,?,?,?,?,?,`+s.jobClock()+`,?,?) ON CONFLICT(id) DO NOTHING`), id, sender, from, user, "Undelivered Mail Returned to Sender", data, now.UnixNano(), OutboundDSNOrigin)
			if err != nil {
				return err
			}
		}
	}
	if err = jobLeaseResult(tx.ExecContext(ctx, s.rebind(`DELETE FROM outbound_queue WHERE id=? AND lease_token=? AND lease_until>`+s.jobClock()), it.ID, it.LeaseToken)); err != nil {
		return err
	}
	return tx.Commit()
}

func scanOutboundRows(rows *sql.Rows) ([]*OutboundItem, error) {
	defer rows.Close()
	var out []*OutboundItem
	for rows.Next() {
		it := &OutboundItem{}
		if err := rows.Scan(
			&it.ID, &it.EnvelopeFrom, &it.EnvelopeTo, &it.MessageID, &it.Data,
			&it.Attempts, &it.MaxAttempts, &it.NextAttempt, &it.LastError,
			&it.CreatedAt, &it.UpdatedAt, &it.LeaseUntil,
		); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) ListOutbound(ctx context.Context, limit int) ([]*OutboundItem, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	q := s.rebind(`SELECT id, envelope_from, envelope_to, message_id, data, attempts, max_attempts,
		next_attempt_at, last_error, created_at, updated_at, lease_until
		FROM outbound_queue ORDER BY next_attempt_at LIMIT ?`)
	rows, err := s.db.QueryContext(ctx, q, limit)
	if err != nil {
		return nil, err
	}
	return scanOutboundRows(rows)
}

func (s *Store) GetOutbound(ctx context.Context, id string) (*OutboundItem, error) {
	q := s.rebind(`SELECT id, envelope_from, envelope_to, message_id, data, attempts, max_attempts,
		next_attempt_at, last_error, created_at, updated_at, lease_until
		FROM outbound_queue WHERE id = ?`)
	row := s.db.QueryRowContext(ctx, q, id)
	it := &OutboundItem{}
	err := row.Scan(
		&it.ID, &it.EnvelopeFrom, &it.EnvelopeTo, &it.MessageID, &it.Data,
		&it.Attempts, &it.MaxAttempts, &it.NextAttempt, &it.LastError,
		&it.CreatedAt, &it.UpdatedAt, &it.LeaseUntil,
	)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return it, nil
}

func (s *Store) RescheduleOutbound(ctx context.Context, id string, attempts int, nextAttempt time.Time, lastError string) error {
	now := time.Now().UTC()
	q := s.rebind(`UPDATE outbound_queue SET attempts = ?, next_attempt_at = ?, last_error = ?, updated_at = ?,lease_token='',lease_until=0 WHERE id = ? AND lease_until<=` + s.jobClock())
	result, err := s.db.ExecContext(ctx, q, attempts, nextAttempt.UTC(), lastError, now, id)
	return outboundAdminResult(result, err)
}

func (s *Store) DeleteOutbound(ctx context.Context, id string) error {
	q := s.rebind(`DELETE FROM outbound_queue WHERE id = ? AND lease_until<=` + s.jobClock())
	result, err := s.db.ExecContext(ctx, q, id)
	return outboundAdminResult(result, err)
}

func (s *Store) CountOutbound(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbound_queue`).Scan(&n)
	return n, err
}

// nil domains means global; an empty non-nil slice means no access.
func (s *Store) ListOutboundScoped(ctx context.Context, domains []string, limit, offset int) ([]*OutboundItem, int64, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	where := ""
	args := []any{}
	if domains != nil {
		if len(domains) == 0 {
			return []*OutboundItem{}, 0, nil
		}
		conditions := []string{}
		for _, domain := range domains {
			conditions = append(conditions, "LOWER(SUBSTR(envelope_from, LENGTH(envelope_from) - LENGTH(?) + 1)) = ?")
			suffix := "@" + strings.ToLower(domain)
			args = append(args, suffix, suffix)
		}
		where = " WHERE (" + strings.Join(conditions, " OR ") + ")"
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, s.rebind("SELECT COUNT(*) FROM outbound_queue"+where), args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if offset < 0 {
		offset = 0
	}
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT id,envelope_from,envelope_to,message_id,data,attempts,max_attempts,next_attempt_at,last_error,created_at,updated_at,lease_until FROM outbound_queue`+where+` ORDER BY next_attempt_at,id LIMIT ? OFFSET ?`), args...)
	if err != nil {
		return nil, 0, err
	}
	items, err := scanOutboundRows(rows)
	return items, total, err
}

var ErrOutboundBusy = errors.New("outbound message is being delivered or no longer exists")

func outboundAdminResult(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrOutboundBusy
	}
	return nil
}
