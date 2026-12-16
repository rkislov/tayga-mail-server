// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	FlowDiagnosticLimit = 64 // per user, on either side of startup
	FlowDiagnosticBatch = 128
)

// FlowDiagnostic is a completed, authenticated operation. Details is produced
// from the diagnostics DTO, never from a protocol payload or a request trace.
type FlowDiagnostic struct {
	UserID, RequestID string
	At                time.Time
	Summary           string // failure, a successful sync protocol, or empty
	Details           string
	Sync              []FlowSyncResult // write-only, never part of the diagnostic payload
}

func (s *Store) WriteFlowDiagnostics(ctx context.Context, events []FlowDiagnostic, started time.Time) error {
	if len(events) == 0 {
		return nil
	}
	if len(events) > FlowDiagnosticBatch {
		return fmt.Errorf("oversized FlowSync diagnostic batch")
	}
	args := make([]any, 0, len(events)*5)
	owners := make(map[string]bool)
	hasSync := false
	for _, e := range events {
		args = append(args, e.RequestID, e.UserID, e.At.UnixNano(), e.Summary, e.Details)
		owners[e.UserID] = true
		hasSync = hasSync || len(e.Sync) != 0
	}

	// An account can disappear between recording and flushing the batch.
	// Skip it without losing unrelated accounts, and allow idempotent retries.
	values := strings.TrimSuffix(strings.Repeat("(?,?,CAST(? AS BIGINT),?,?),", len(events)), ",")
	insert := `WITH batch(r,u,ts,k,v) AS (VALUES ` + values + `)
		INSERT INTO flowsync_diagnostics(request_id,user_id,occurred_ns,summary,details)
		SELECT r,u,ts,k,v FROM batch WHERE EXISTS (SELECT 1 FROM users WHERE id=batch.u)
		ON CONFLICT(request_id) DO NOTHING`
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if hasSync {
		err = s.insertSyncDiagnostics(ctx, tx, s.rebind(insert), args, events)
	} else {
		_, err = tx.ExecContext(ctx, s.rebind(insert), args...)
	}
	if err != nil {
		return err
	}

	// The initial client sync can issue hundreds of requests. Keep a separate
	// pre-start window and preserve the latest error and syncs beyond both lists.
	prune := `DELETE FROM flowsync_diagnostics WHERE request_id IN (
		SELECT request_id FROM (
			SELECT request_id, summary,
				ROW_NUMBER() OVER (PARTITION BY user_id, CASE WHEN occurred_ns < ? THEN 0 ELSE 1 END
					ORDER BY occurred_ns DESC,request_id DESC) AS position_in_window,
				ROW_NUMBER() OVER (PARTITION BY user_id, summary
					ORDER BY occurred_ns DESC,request_id DESC) AS position_in_summary
			FROM flowsync_diagnostics WHERE user_id IN (` + placeholders(len(owners)) + `)
		) ranked WHERE position_in_window > ? AND (summary='' OR position_in_summary > 1)
	)`
	args = []any{started.UnixNano()}
	for user := range owners {
		args = append(args, user)
	}
	args = append(args, FlowDiagnosticLimit)
	if _, err = tx.ExecContext(ctx, s.rebind(prune), args...); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ReadFlowDiagnostics(ctx context.Context, userID string, since time.Time) ([]FlowDiagnostic, error) {
	// Three possible successful sync protocols and the last failure.
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT request_id,occurred_ns,summary,details
		FROM flowsync_diagnostics WHERE user_id=? AND occurred_ns>=?
		ORDER BY occurred_ns DESC,request_id DESC LIMIT ?`), userID, since.UnixNano(), 2*FlowDiagnosticLimit+4)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FlowDiagnostic
	for rows.Next() {
		var e FlowDiagnostic
		var ns int64
		if err = rows.Scan(&e.RequestID, &ns, &e.Summary, &e.Details); err != nil {
			return nil, err
		}
		e.UserID, e.At = userID, time.Unix(0, ns).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) PurgeFlowDiagnostics(ctx context.Context, before time.Time) error {
	if _, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM flowsync_incidents WHERE failures < 3 AND last_ns < ?`), before.UnixNano()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM flowsync_diagnostics WHERE occurred_ns < ?`), before.UnixNano())
	return err
}
