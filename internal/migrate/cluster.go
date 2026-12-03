package migrate

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/ha"
	"github.com/tayga/tms/internal/storage"
)

func (s *Service) SetClusterImports(node cluster.Node, writers ha.WriterGate) error {
	if !s.postgres || node.ID == "" || node.Incarnation == "" || writers == nil {
		return errors.New("cluster import requires PostgreSQL, incarnation and writer gate")
	}
	s.clusterOwner = &node
	s.writers = writers
	return nil
}

func importLeaseResult(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return storage.ErrImportLease
	}
	return nil
}

func (s *Service) claimImport(ctx context.Context) (*Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,user_id FROM migration_jobs j WHERE kind IN ('imap','caldav','carddav') AND (status='pending' OR (status='running' AND lease_until<=extract(epoch FROM clock_timestamp()))) AND NOT EXISTS(SELECT 1 FROM dynamic_cluster_accounts a WHERE a.account_id='mail:' || j.user_id AND (a.node_id<>$1 OR a.incarnation<>$2)) ORDER BY created_at,id LIMIT 100`, s.clusterOwner.ID, s.clusterOwner.Incarnation)
	if err != nil {
		return nil, err
	}
	type candidate struct{ id, user string }
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err = rows.Scan(&c.id, &c.user); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, c := range candidates {
		if s.writers.AllowWrite(ctx, c.user) != nil {
			continue
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		var id string
		err = tx.QueryRowContext(ctx, `SELECT id FROM migration_jobs WHERE id=$1 AND kind IN ('imap','caldav','carddav') AND (status='pending' OR (status='running' AND lease_until<=extract(epoch FROM clock_timestamp()))) FOR UPDATE SKIP LOCKED`, c.id).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			tx.Rollback()
			continue
		}
		if err != nil {
			tx.Rollback()
			return nil, err
		}
		token := storage.NewID()
		_, err = tx.ExecContext(ctx, `UPDATE migration_jobs SET status='running',lease_token=$1,lease_until=floor(extract(epoch FROM clock_timestamp()))::bigint+60,updated_at=clock_timestamp(),started_at=COALESCE(started_at,clock_timestamp()) WHERE id=$2`, token, id)
		if err != nil {
			tx.Rollback()
			return nil, err
		}
		if err = tx.Commit(); err != nil {
			return nil, err
		}
		job, err := s.getJobInternal(ctx, id)
		if err != nil {
			return nil, err
		}
		job.LeaseToken = token
		return job, nil
	}
	return nil, nil
}

func (s *Service) checkImportLease(ctx context.Context, j *Job) error {
	if j.LeaseToken == "" {
		if s.clusterOwner != nil {
			return storage.ErrImportLease
		}
		return ctx.Err()
	}
	if s.writers != nil {
		if err := s.writers.AllowWrite(ctx, j.UserID); err != nil {
			return errors.Join(storage.ErrImportLease, err)
		}
	}
	var valid bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM migration_jobs WHERE id=$1 AND user_id=$2 AND kind=$4 AND status='running' AND lease_token=$3 AND lease_until>extract(epoch FROM clock_timestamp()))`, j.ID, j.UserID, j.LeaseToken, j.Kind).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return storage.ErrImportLease
	}
	return nil
}

func (s *Service) renewImportLease(ctx context.Context, j *Job) error {
	if err := s.checkImportLease(ctx, j); err != nil {
		return err
	}
	// Object commits lock this same row. Do not cancel a valid import merely
	// because its own atomic write is briefly busy; recheck the lease instead.
	r, err := s.db.ExecContext(ctx, `UPDATE migration_jobs SET lease_until=floor(extract(epoch FROM clock_timestamp()))::bigint+60 WHERE id IN (SELECT id FROM migration_jobs WHERE id=$1 AND lease_token=$2 AND status='running' AND lease_until>extract(epoch FROM clock_timestamp()) FOR UPDATE SKIP LOCKED)`, j.ID, j.LeaseToken)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return s.checkImportLease(ctx, j)
	}
	return nil
}

func (s *Service) maintainImportLease(ctx context.Context, cancel context.CancelFunc, j *Job) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			deadline, stop := context.WithTimeout(ctx, 5*time.Second)
			err := s.renewImportLease(deadline, j)
			stop()
			if err != nil {
				cancel()
				return
			}
		}
	}
}
