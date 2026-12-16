// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"errors"
	"time"
)

// EWSRecoveryFolder deliberately excludes paths, message details and cursors.
type EWSRecoveryFolder struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Role        string     `json:"role"`
	Total       int64      `json:"total"`
	RequestedAt *time.Time `json:"requested_at,omitempty"`
}

var ErrEWSRecoveryRecent = errors.New("EWS folder recovery already requested recently")

func (s *Store) ListEWSRecoveryFolders(ctx context.Context, userID string) ([]EWSRecoveryFolder, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT b.id,b.name,b.ews_recovery_ns,
   (SELECT count(*) FROM messages m WHERE m.mailbox_id=b.id)
   FROM mailboxes b WHERE b.user_id=? ORDER BY b.name`), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EWSRecoveryFolder{}
	for rows.Next() {
		var f EWSRecoveryFolder
		var ns int64
		if err := rows.Scan(&f.ID, &f.Name, &ns, &f.Total); err != nil {
			return nil, err
		}
		if ns > 0 {
			t := time.Unix(0, ns).UTC()
			f.RequestedAt = &t
		}
		f.Role = SystemMailboxRole(f.Name)
		out = append(out, f)
	}
	return out, rows.Err()
}

// One owner-scoped compare-and-set protects against double clicks and concurrent
// administrators. This never updates IMAP UIDVALIDITY, messages or device keys.
func (s *Store) ScheduleEWSFolderRecovery(ctx context.Context, userID, folderID string) (time.Time, error) {
	now := time.Now().UTC()
	result, err := s.db.ExecContext(ctx, s.rebind(`UPDATE mailboxes SET ews_recovery_ns=?
   WHERE id=? AND user_id=? AND ews_recovery_ns<=?`), now.UnixNano(), folderID, userID, now.Add(-10*time.Minute).UnixNano())
	if err != nil {
		return time.Time{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return time.Time{}, err
	}
	if n == 0 {
		box, err := s.GetMailboxByID(ctx, folderID)
		if err != nil {
			return time.Time{}, err
		}
		if box.UserID != userID {
			return time.Time{}, ErrNotFound
		}
		return time.Time{}, ErrEWSRecoveryRecent
	}
	return now, nil
}
