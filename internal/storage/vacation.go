package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	VacationDisabled  = "Disabled"
	VacationEnabled   = "Enabled"
	VacationScheduled = "Scheduled"
	VacationNone      = "None"
	VacationKnown     = "Known"
	VacationAll       = "All"
)

var ErrInvalidVacation = errors.New("invalid automatic reply settings")

type VacationSettings struct {
	Revision         string
	State            string
	ExternalAudience string
	Subject          string
	InternalReply    string
	ExternalReply    string
	Start, End       time.Time
}

func (v VacationSettings) Active(at time.Time) bool {
	return v.State == VacationEnabled ||
		v.State == VacationScheduled && !at.Before(v.Start) && at.Before(v.End)
}

func (s *Store) GetVacation(ctx context.Context, userID string) (VacationSettings, error) {
	var v VacationSettings
	var start, end int64
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT revision,state,external_audience,subject,internal_reply,external_reply,start_at,end_at
		FROM vacation_settings WHERE user_id=?`), userID).Scan(&v.Revision, &v.State, &v.ExternalAudience, &v.Subject, &v.InternalReply, &v.ExternalReply, &start, &end)
	if errors.Is(err, sql.ErrNoRows) {
		return VacationSettings{State: VacationDisabled, ExternalAudience: VacationNone}, nil
	}
	if start != 0 {
		v.Start = time.UnixMilli(start).UTC()
	}
	if end != 0 {
		v.End = time.UnixMilli(end).UTC()
	}
	return v, err
}

func vacationTimestamp(value time.Time) int64 {
	if value.IsZero() {
		return 0
	}
	return value.UnixMilli()
}

func (s *Store) SaveVacation(ctx context.Context, userID string, v VacationSettings) error {
	switch v.State {
	case VacationDisabled, VacationEnabled, VacationScheduled:
	default:
		return ErrInvalidVacation
	}
	switch v.ExternalAudience {
	case VacationNone, VacationKnown, VacationAll:
	default:
		return ErrInvalidVacation
	}
	start, end := vacationTimestamp(v.Start), vacationTimestamp(v.End)
	if (start == 0) != (end == 0) || start != 0 && start >= end || v.State == VacationScheduled && start == 0 {
		return ErrInvalidVacation
	}
	if len(v.Subject) > 512 || strings.ContainsFunc(v.Subject, unicode.IsControl) ||
		len(v.InternalReply) > 256<<10 || len(v.ExternalReply) > 256<<10 ||
		!utf8.ValidString(v.Subject) || !utf8.ValidString(v.InternalReply) || !utf8.ValidString(v.ExternalReply) ||
		strings.ContainsRune(v.InternalReply, 0) || strings.ContainsRune(v.ExternalReply, 0) {
		return ErrInvalidVacation
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// An unchanged save retains the reply history. A changed reply or period
	// starts a new vacation and can safely reply to the same sender again.
	revision := NewID()
	result, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO vacation_settings
		(user_id,revision,state,external_audience,subject,internal_reply,external_reply,start_at,end_at)
		VALUES (?,?,?,?,?,?,?,?,?) ON CONFLICT (user_id) DO UPDATE SET revision=excluded.revision,
		state=excluded.state,external_audience=excluded.external_audience,subject=excluded.subject,
		internal_reply=excluded.internal_reply,external_reply=excluded.external_reply,start_at=excluded.start_at,end_at=excluded.end_at
		WHERE vacation_settings.state<>excluded.state OR vacation_settings.external_audience<>excluded.external_audience
		OR vacation_settings.subject<>excluded.subject OR vacation_settings.internal_reply<>excluded.internal_reply
		OR vacation_settings.external_reply<>excluded.external_reply OR vacation_settings.start_at<>excluded.start_at
		OR vacation_settings.end_at<>excluded.end_at`), userID, revision, v.State, v.ExternalAudience, v.Subject, v.InternalReply, v.ExternalReply, start, end)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 0 {
		if _, err = tx.ExecContext(ctx, s.rebind(`DELETE FROM vacation_replies WHERE user_id=? AND revision<>?`), userID, revision); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CommitVacationReply records the sender and hands the reply over to local or
// outbound mail in one transaction. build writes the local Maildir file and
// must not access the database while the write transaction is open.
func (s *Store) CommitVacationReply(ctx context.Context, userID, revision string, reply OutboundItem, build func() (*Message, error)) (*Message, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Lock the current settings before reserving a recipient, in the same
	// order as SaveVacation. A stale delivery may not resurrect an old reply.
	locked, err := tx.ExecContext(ctx, s.rebind(`UPDATE vacation_settings SET revision=revision WHERE user_id=? AND revision=?`), userID, revision)
	if err != nil {
		return nil, err
	}
	n, err := locked.RowsAffected()
	if err != nil || n == 0 {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO vacation_replies (user_id,revision,sender)
		VALUES (?,?,?) ON CONFLICT (user_id,revision,sender) DO NOTHING`), userID, revision, strings.ToLower(reply.EnvelopeTo))
	if err != nil {
		return nil, err
	}
	n, err = result.RowsAffected()
	if err != nil || n == 0 {
		return nil, err
	}
	var message *Message
	if build == nil {
		_, err = s.enqueueOutbound(ctx, tx, &reply)
	} else {
		message, err = build()
		if err == nil {
			message, err = s.insertMessageTx(ctx, tx, message, "")
		}
	}
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return message, nil
}
