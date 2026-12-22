// SPDX-License-Identifier: Apache-2.0
package storage

import "context"

// Only explicitly queued mailboxes participate. Never enumerate unrelated
// settings (which include encrypted account connections) in a worker.
const CalendarHistoryPrefix = "calendar.history.v1."

func (s *Store) CalendarHistoryJobs(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT key,value FROM settings WHERE key LIKE ?`), CalendarHistoryPrefix+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := make(map[string]string)
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		jobs[key] = raw
	}
	return jobs, rows.Err()
}
