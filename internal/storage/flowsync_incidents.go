// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
)

// FlowSyncResult represents a single sync stream in a completed request. Key is
// the stream digest. Only server-defined labels, never device or collection IDs,
// are passed to the incident store.
type FlowSyncResult struct {
	Key, Protocol, Client, Command, Folder string
	Failed                                 bool
}

type SyncIncident struct {
	Key, UserID, Email, Protocol, Client, Command, Folder string
	Since, Last                                           time.Time
	Failures                                              int
}

const (
	syncFailureWindow = 15 * time.Minute
	syncStreamLimit   = 256 // per account, including pending and recently recovered streams
)

const incidentFields = `i.stream_key,i.user_id,i.protocol,i.client,i.command,i.folder,
    i.since_ns,i.last_ns,i.failures,`

func (i *SyncIncident) scan(rows *sql.Rows, extra *string) error {
	var since, last int64
	if err := rows.Scan(&i.Key, &i.UserID, &i.Protocol, &i.Client, &i.Command, &i.Folder, &since, &last, &i.Failures, extra); err != nil {
		return err
	}
	i.Since, i.Last = time.Unix(0, since).UTC(), time.Unix(0, last).UTC()
	return nil
}

// SyncIncidents returns only open incidents. The address is read at report time
// so an account rename neither leaks its old address nor changes the stream.
func (s *Store) SyncIncidents(ctx context.Context) ([]SyncIncident, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+incidentFields+`u.email FROM flowsync_incidents i
        JOIN users u ON u.id=i.user_id WHERE i.failures>=3 ORDER BY i.user_id,i.stream_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SyncIncident
	for rows.Next() {
		var i SyncIncident
		if err := i.scan(rows, &i.Email); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// Before the third failure, Since and Last are the two candidates in the
// sliding window. Once open, an incident stays open until this stream succeeds.
func (i *SyncIncident) observe(at time.Time, failed bool) {
	switch {
	case !failed:
		i.Failures = 0
	case i.Failures >= 3:
		i.Failures = min(i.Failures+1, 2147483647)
	case i.Failures == 0 || at.Sub(i.Last) > syncFailureWindow:
		i.Since, i.Failures = at, 1
	case at.Sub(i.Since) > syncFailureWindow:
		i.Since, i.Failures = i.Last, 2
	default:
		i.Failures++
	}
	i.Last = at
}

// Keep the last server-generated request ID to reject a retry even if the
// diagnostic row for that exact timestamp has already been pruned.
type syncStream struct {
	SyncIncident
	lastRequest string
}

type syncStreams map[string]syncStream

func (streams syncStreams) makeRoom() bool {
	if len(streams) < syncStreamLimit {
		return true
	}
	var evict syncStream
	for _, i := range streams {
		if i.Failures >= 3 {
			continue
		}
		if evict.Key == "" || i.Last.Before(evict.Last) {
			evict = i
		}
	}
	if evict.Key == "" {
		return false // Never resolve an active incident by eviction.
	}
	delete(streams, evict.Key)
	return true
}

// Only newly inserted diagnostics participate, even when a flush is retried.
// The indexed existence check piggybacks on the history insert: healthy batches
// need no extra SQL statements and do not write rows for successful streams.
func (s *Store) insertSyncDiagnostics(ctx context.Context, tx *sql.Tx, insert string, args []any, events []FlowDiagnostic) error {
	rows, err := tx.QueryContext(ctx, insert+` RETURNING request_id, EXISTS (
        SELECT 1 FROM flowsync_incidents i WHERE i.user_id=flowsync_diagnostics.user_id AND i.failures>0)`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	inserted := map[string]bool{}
	for rows.Next() {
		var id string
		var dirty bool
		if err = rows.Scan(&id, &dirty); err != nil {
			return err
		}
		inserted[id] = dirty
	}
	if err = rows.Err(); err != nil {
		return err
	}

	byUser := map[string]syncStreams{}
	var batch []FlowDiagnostic
	var owners []any
	for _, e := range events {
		dirty, ok := inserted[e.RequestID]
		if !ok {
			continue
		}
		delete(inserted, e.RequestID)
		if len(e.Sync) == 0 {
			continue
		}
		batch = append(batch, e)
		if byUser[e.UserID] == nil && (dirty || slices.ContainsFunc(e.Sync, func(r FlowSyncResult) bool { return r.Failed })) {
			byUser[e.UserID] = syncStreams{}
			owners = append(owners, e.UserID)
		}
	}
	if len(owners) == 0 {
		return nil
	}
	ids := "(" + placeholders(len(owners)) + ")"
	if s.dialect == DialectPostgres {
		// Serialize first failures too, when there is no stream row to lock yet.
		if _, err = tx.ExecContext(ctx, s.rebind("SELECT id FROM users WHERE id IN "+ids+" ORDER BY id FOR NO KEY UPDATE"), owners...); err != nil {
			return err
		}
	}
	state, err := tx.QueryContext(ctx, s.rebind(`SELECT `+incidentFields+`i.last_request_id FROM flowsync_incidents i WHERE i.user_id IN `+ids), owners...)
	if err != nil {
		return err
	}
	defer state.Close()
	var before []syncStream
	for state.Next() {
		var i syncStream
		if err := i.scan(state, &i.lastRequest); err != nil {
			return err
		}
		before = append(before, i)
		byUser[i.UserID][i.Key] = i
	}
	if err = state.Err(); err != nil {
		return err
	}
	slices.SortStableFunc(batch, func(a, b FlowDiagnostic) int { return a.At.Compare(b.At) })
	for _, e := range batch {
		streams := byUser[e.UserID]
		if streams == nil {
			continue
		}
		for _, r := range e.Sync {
			i, ok := streams[r.Key]
			if ok && (e.At.Before(i.Last) || i.lastRequest == e.RequestID || (i.Failures == 0 && !r.Failed)) {
				continue
			}
			if !ok {
				if !r.Failed || !streams.makeRoom() {
					continue
				}
				i.SyncIncident = SyncIncident{Key: r.Key, UserID: e.UserID, Protocol: r.Protocol, Command: r.Command}
			}
			if r.Failed {
				i.Client, i.Folder = r.Client, r.Folder
			}
			i.observe(e.At, r.Failed)
			i.lastRequest = e.RequestID
			streams[i.Key] = i
		}
	}
	return s.saveSyncStreams(ctx, tx, byUser, before)
}

func (s *Store) saveSyncStreams(ctx context.Context, tx *sql.Tx, byUser map[string]syncStreams, before []syncStream) error {
	// A zero-count row remembers recovery across history pruning. Discard
	// these and incomplete streaks during the regular diagnostic sweep.
	var evicted []any
	for _, old := range before {
		m := byUser[old.UserID]
		if cur, ok := m[old.Key]; !ok {
			evicted = append(evicted, old.UserID, old.Key)
		} else if cur == old {
			delete(m, old.Key)
		}
	}
	for chunk := range slices.Chunk(evicted, 900) {
		values := strings.TrimSuffix(strings.Repeat("(?,?),", len(chunk)/2), ",")
		if _, err := tx.ExecContext(ctx, s.rebind("DELETE FROM flowsync_incidents WHERE (user_id,stream_key) IN (VALUES "+values+")"), chunk...); err != nil {
			return err
		}
	}
	var changed []syncStream
	for _, m := range byUser {
		for _, i := range m {
			changed = append(changed, i)
		}
	}
	for chunk := range slices.Chunk(changed, 90) {
		values := strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?,?,?),", len(chunk)), ",")
		stmt := `INSERT INTO flowsync_incidents(user_id,stream_key,protocol,client,command,folder,since_ns,last_ns,failures,last_request_id)
            VALUES ` + values + ` ON CONFLICT(user_id,stream_key) DO UPDATE SET
            client=excluded.client,folder=excluded.folder,since_ns=excluded.since_ns,
            last_ns=excluded.last_ns,failures=excluded.failures,last_request_id=excluded.last_request_id`
		args := make([]any, 0, len(chunk)*10)
		for _, i := range chunk {
			args = append(args, i.UserID, i.Key, i.Protocol, i.Client, i.Command, i.Folder, i.Since.UnixNano(), i.Last.UnixNano(), i.Failures, i.lastRequest)
		}
		if _, err := tx.ExecContext(ctx, s.rebind(stmt), args...); err != nil {
			return err
		}
	}
	return nil
}
