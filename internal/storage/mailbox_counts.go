package storage

import (
	"context"
	"database/sql"
	"strings"
)

type MailboxMessageCounts struct {
	Total, Unread int
}

// MailboxCountsReader is optional so adapters without aggregate support keep
// their existing ListMessages behavior. Callers must authorize the mailbox IDs.
type MailboxCountsReader interface {
	CountMailboxMessages(context.Context, []string) (map[string]MailboxMessageCounts, error)
}

// CountMailboxMessages transfers flag groups, never full message metadata.
// Evaluate flags with HasFlag in Go to preserve exact token, case and Unicode
// whitespace semantics, including legacy values. No count cache is retained.
func (s *Store) CountMailboxMessages(ctx context.Context, ids []string) (map[string]MailboxMessageCounts, error) {
	result := make(map[string]MailboxMessageCounts, len(ids))
	unique := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, exists := result[id]; !exists {
			unique = append(unique, id)
			result[id] = MailboxMessageCounts{}
		}
	}
	if len(unique) == 0 {
		return result, ctx.Err()
	}
	var options *sql.TxOptions
	if s.dialect == DialectPostgres {
		options = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	tx, err := s.db.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Stay below SQLite's variable limit, retaining one snapshot across chunks.
	for start := 0; start < len(unique); start += 500 {
		part := unique[start:min(start+500, len(unique))]
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		collation := "BINARY"
		if s.dialect == DialectPostgres {
			collation = `"C"`
		}
		query := `SELECT mailbox_id, flags COLLATE ` + collation + `, count(*) FROM messages WHERE mailbox_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(part)), ",") + `) GROUP BY mailbox_id, flags COLLATE ` + collation
		rows, err := tx.QueryContext(ctx, s.rebind(query), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, flags string
			var n int
			if err = rows.Scan(&id, &flags, &n); err != nil {
				rows.Close()
				return nil, err
			}
			counts := result[id]
			counts.Total += n
			if !HasFlag(flags, `\Seen`) {
				counts.Unread += n
			}
			result[id] = counts
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}
