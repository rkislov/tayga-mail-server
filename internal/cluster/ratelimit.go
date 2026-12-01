package cluster

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"
)

// CheckMailSchema verifies provisioning without DDL in a serving process.
func (d *Directory) CheckMailSchema(ctx context.Context) error {
	if d == nil || d.DB == nil {
		return ErrUnavailable
	}
	rows, err := d.DB.QueryContext(ctx, `SELECT scope,key_hash,hits,expires_at FROM dynamic_cluster_rate_limits WHERE false`)
	if err != nil {
		return err
	}
	return rows.Close()
}

// TakeRate uses the database clock and an atomic row update so limits do not
// grow with the number of ingress nodes. Raw IPs and email addresses aren't
// stored in cluster counters. A database error must fail closed at the caller.
func (d *Directory) TakeRate(ctx context.Context, scope, key string, limit int, window time.Duration) (bool, error) {
	if limit <= 0 || window <= 0 || key == "" {
		return true, nil
	}
	if d == nil || d.DB == nil {
		return false, ErrUnavailable
	}
	var hits int64
	err := d.DB.QueryRowContext(ctx, `INSERT INTO dynamic_cluster_rate_limits(scope,key_hash,hits,expires_at)
VALUES($1,$2,1,statement_timestamp()+$3::interval)
ON CONFLICT(scope,key_hash) DO UPDATE SET
 hits=CASE WHEN dynamic_cluster_rate_limits.expires_at<=statement_timestamp() THEN 1 ELSE LEAST(dynamic_cluster_rate_limits.hits,$4::bigint)+1 END,
 expires_at=CASE WHEN dynamic_cluster_rate_limits.expires_at<=statement_timestamp() THEN statement_timestamp()+$3::interval ELSE dynamic_cluster_rate_limits.expires_at END
RETURNING hits`, scope, fmt.Sprintf("%x", sha256.Sum256([]byte(key))), window.String(), limit).Scan(&hits)
	return err == nil && hits <= int64(limit), err
}

// CleanRates bounds retained keys after traffic from previously unseen IPs.
// Cleanup is idempotent and can run on every backend without an exclusive job.
func (d *Directory) CleanRates(ctx context.Context) error {
	if d == nil || d.DB == nil {
		return ErrUnavailable
	}
	_, err := d.DB.ExecContext(ctx, `DELETE FROM dynamic_cluster_rate_limits WHERE ctid IN (SELECT ctid FROM dynamic_cluster_rate_limits WHERE expires_at<statement_timestamp() ORDER BY expires_at LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
	return err
}
