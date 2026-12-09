package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var ErrJobLease = errors.New("background job lease or backend ownership lost")

type BackgroundOwner struct {
	NodeID, Incarnation string
	Timeout             time.Duration
}

func (s *Store) jobClock() string {
	if s.dialect == DialectPostgres {
		return `floor(extract(epoch FROM clock_timestamp())*1000)::bigint`
	}
	return `CAST(ROUND((julianday('now')-2440587.5)*86400000) AS INTEGER)`
}

// Lock only the account assignment, never the node row. Heartbeats and the
// infrastructure fencer must remain able to act while filesystem I/O is slow.
func (s *Store) checkJobOwnerTx(ctx context.Context, tx *sql.Tx, owner *BackgroundOwner, user string) error {
	if owner == nil {
		return nil
	}
	if s.dialect != DialectPostgres || owner.NodeID == "" || owner.Incarnation == "" {
		return ErrJobLease
	}
	timeout := owner.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if user != "" {
		var node, incarnation string
		err := tx.QueryRowContext(ctx, `SELECT node_id,incarnation FROM dynamic_cluster_accounts WHERE account_id=$1 FOR SHARE`, "mail:"+user).Scan(&node, &incarnation)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrJobLease
		}
		if err != nil {
			return err
		}
		if node != owner.NodeID || incarnation != owner.Incarnation {
			return ErrJobLease
		}
	}
	var alive bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dynamic_cluster_nodes WHERE node_id=$1 AND incarnation=$2 AND state IN ('ready','draining') AND heartbeat>clock_timestamp()-$3::interval)`, owner.NodeID, owner.Incarnation, timeout.String()).Scan(&alive)
	if err != nil {
		return err
	}
	if !alive {
		return ErrJobLease
	}
	return nil
}

func jobLeaseResult(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrJobLease
	}
	return nil
}

type travelJobContextKey struct{}

func WithTravelJob(ctx context.Context, job *TravelJob) context.Context {
	return context.WithValue(ctx, travelJobContextKey{}, *job)
}

func (s *Store) checkTravelJobTx(ctx context.Context, tx *sql.Tx, user, message string) error {
	job, ok := ctx.Value(travelJobContextKey{}).(TravelJob)
	if !ok {
		return nil
	}
	if job.UserID != user || message != "" && job.MessageID != message || job.Token == "" {
		return ErrJobLease
	}
	if err := s.checkJobOwnerTx(ctx, tx, job.Owner, user); err != nil {
		return err
	}
	q := `SELECT message_id FROM travel_jobs WHERE message_id=? AND user_id=? AND state='pending' AND lease_token=? AND lease_until>` + s.jobClock()
	if s.dialect == DialectPostgres {
		q += ` FOR UPDATE`
	}
	var id string
	err := tx.QueryRowContext(ctx, s.rebind(q), job.MessageID, user, job.Token).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrJobLease
	}
	return err
}

// Candidate filters run before LIMIT, so a failed owner's backlog cannot
// starve a live backend. Missing assignments must pass the runtime writer gate.
func (s *Store) PendingTravelJobsForNode(ctx context.Context, owner BackgroundOwner) ([]TravelJob, error) {
	if s.dialect != DialectPostgres || owner.NodeID == "" || owner.Incarnation == "" {
		return nil, ErrJobLease
	}
	clock := s.jobClock()
	rows, err := s.db.QueryContext(ctx, `SELECT j.message_id,j.user_id FROM travel_jobs j JOIN users u ON u.id=j.user_id WHERE j.state='pending' AND j.next_attempt<=`+clock+` AND j.lease_until<=`+clock+` AND u.enabled=TRUE AND NOT EXISTS(SELECT 1 FROM dynamic_cluster_accounts a WHERE a.account_id='mail:'||j.user_id AND (a.node_id<>$1 OR a.incarnation<>$2)) ORDER BY j.next_attempt,j.message_id LIMIT 100`, owner.NodeID, owner.Incarnation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TravelJob{}
	for rows.Next() {
		var j TravelJob
		if err = rows.Scan(&j.MessageID, &j.UserID); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) PendingCalendarDeliveriesForNode(ctx context.Context, owner BackgroundOwner) ([]CalendarDelivery, error) {
	if s.dialect != DialectPostgres || owner.NodeID == "" || owner.Incarnation == "" {
		return nil, ErrJobLease
	}
	clock := s.jobClock()
	rows, err := s.db.QueryContext(ctx, `SELECT j.id,j.recipient_user_id FROM calendar_deliveries j WHERE j.state<>'done' AND j.next_attempt<=`+clock+` AND j.lease_until<=`+clock+` AND (j.kind<>'welcome' OR EXISTS(SELECT 1 FROM users u WHERE u.id=j.welcome_user_id AND u.enabled=TRUE)) AND (j.recipient_user_id='' OR NOT EXISTS(SELECT 1 FROM dynamic_cluster_accounts a WHERE a.account_id='mail:'||j.recipient_user_id AND (a.node_id<>$1 OR a.incarnation<>$2))) ORDER BY j.created_at,j.id LIMIT 100`, owner.NodeID, owner.Incarnation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CalendarDelivery{}
	for rows.Next() {
		var j CalendarDelivery
		if err = rows.Scan(&j.ID, &j.RecipientUserID); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) beginJobWrite(ctx context.Context, table string) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err = s.boundBackgroundTx(ctx, tx); err != nil {
		tx.Rollback()
		return nil, err
	}
	if s.dialect == DialectSQLite {
		// Reserve the SQLite writer before reading a candidate; two process-local
		// handles must not both upgrade a read snapshot to a writer.
		column := "lease_until"
		if table == "mail_snoozes" {
			column = "wake_at"
		}
		if _, err = tx.ExecContext(ctx, "UPDATE "+table+" SET "+column+"="+column+" WHERE 1=0"); err != nil {
			tx.Rollback()
			return nil, err
		}
	}
	return tx, nil
}

func (s *Store) boundBackgroundTx(ctx context.Context, tx *sql.Tx) error {
	if s.dialect != DialectPostgres {
		return nil
	}
	return setBackgroundTxTimeout(ctx, tx, 100*time.Second)
}

func setBackgroundTxTimeout(ctx context.Context, tx *sql.Tx, timeout time.Duration) error {
	_, err := tx.ExecContext(ctx, `SELECT set_config('statement_timeout',$1,true),set_config('idle_in_transaction_session_timeout',$1,true)`, fmt.Sprintf("%dms", timeout.Milliseconds()))
	return err
}
