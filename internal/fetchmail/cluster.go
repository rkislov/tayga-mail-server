package fetchmail

import (
	"context"
	"errors"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/ha"
	"time"
)

// SetClusterOwner is bootstrap-only. Filter foreign assignments before LIMIT
// so an unavailable owner's overdue sources cannot starve healthy users.
func (s *Service) SetClusterOwner(node cluster.Node, writers ha.WriterGate) error {
	if s == nil || !s.postgres || node.ID == "" || node.Incarnation == "" || writers == nil {
		return errors.New("collection cluster requires PostgreSQL, node incarnation and writer gate")
	}
	s.clusterOwner = &node
	s.Writers = writers
	return nil
}

func (s *Service) now(ctx context.Context) (int64, error) {
	if !s.postgres {
		return time.Now().Unix(), nil
	}
	var now int64
	err := s.db.QueryRowContext(ctx, `SELECT floor(extract(epoch FROM clock_timestamp()))::bigint`).Scan(&now)
	return now, err
}

func (s *Service) checkLease(ctx context.Context, a *Source) error {
	if s.clusterOwner == nil {
		return nil
	}
	if a.LeaseToken == "" {
		return errors.New("collection lease unavailable")
	}
	var valid bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mail_sources WHERE id=$1 AND user_id=$2 AND lease_token=$3 AND enabled=1 AND lease_until>extract(epoch FROM clock_timestamp()))`, a.ID, a.UserID, a.LeaseToken).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return errors.New("collection lease expired")
	}
	return nil
}
