package storage

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"time"
)

// MessagePageReader is an optional capability for unfiltered date-ordered mail.
// MIME-decoded text sorting and filesystem attachment filters remain at the API
// layer, with their existing semantics.
type MessagePageReader interface {
	ListMessagePage(context.Context, string, int, int, bool) (MessagePage, error)
}

type MessagePage struct {
	Messages      []*Message
	Total, Offset int
}

// ListMessagePage reads count and rows from one snapshot. It never loads full
// message metadata outside the requested page. Authorization is the caller's
// responsibility, just as for ListMessages.
func (s *Store) ListMessagePage(ctx context.Context, mailbox string, limit, offset int, ascending bool) (MessagePage, error) {
	return s.listMessagePage(ctx, mailbox, limit, offset, ascending, false)
}

// MAPIMessageReader omits messages awaiting IMAP expunge. Filtering must
// happen before applying offsets, otherwise table cursors skip visible rows.
type MAPIMessageReader interface {
	ListMAPIMessagePage(context.Context, string, int, int, bool) (MessagePage, error)
	CountMAPIMessages(context.Context, string) (MailboxMessageCounts, error)
}

func (s *Store) ListMAPIMessagePage(ctx context.Context, mailbox string, limit, offset int, ascending bool) (MessagePage, error) {
	return s.listMessagePage(ctx, mailbox, limit, offset, ascending, true)
}

// Count flag groups using the same token rules as IMAP, including legacy
// mixed case and non-ASCII whitespace. Only MAPI hides the deleted group.
func (s *Store) CountMAPIMessages(ctx context.Context, mailbox string) (MailboxMessageCounts, error) {
	var counts MailboxMessageCounts
	rows, err := s.db.QueryContext(ctx, s.rebind("SELECT flags,count(*) FROM messages WHERE mailbox_id=? GROUP BY flags"), mailbox)
	if err != nil {
		return counts, err
	}
	defer rows.Close()
	for rows.Next() {
		var flags string
		var n int
		if err := rows.Scan(&flags, &n); err != nil {
			return counts, err
		}
		if HasFlag(flags, "\\Deleted") {
			continue
		}
		counts.Total += n
		if !HasFlag(flags, "\\Seen") {
			counts.Unread += n
		}
	}
	return counts, rows.Err()
}

func (s *Store) listMessagePage(ctx context.Context, mailbox string, limit, offset int, ascending, mapi bool) (page MessagePage, err error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	var options *sql.TxOptions
	if s.dialect == DialectPostgres {
		options = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	tx, err := s.db.BeginTx(ctx, options)
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	if s.dialect == DialectPostgres {
		where := " WHERE mailbox_id=?"
		args := []any{mailbox}
		if mapi {
			// Use C for ASCII case folding, adding the Unicode whitespace
			// characters recognized by strings.Fields to the POSIX class.
			const space = "[[:space:]\u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]"
			where += ` AND flags COLLATE "C" !~* ?`
			args = append(args, `(^|`+space+`)\\Deleted($|`+space+`)`)
		}
		if err = tx.QueryRowContext(ctx, s.rebind("SELECT count(*) FROM messages"+where), args...).Scan(&page.Total); err != nil {
			return page, err
		}
		page.Offset = min(offset, page.Total)
		direction := " DESC"
		if ascending {
			direction = " ASC"
		}
		query := `SELECT ` + msgCols + ` FROM messages` + where + ` ORDER BY internal_date` + direction + `, id COLLATE "C"` + direction + ` LIMIT ? OFFSET ?`
		rows, e := tx.QueryContext(ctx, s.rebind(query), append(args, limit, page.Offset)...)
		if e != nil {
			return page, e
		}
		for rows.Next() {
			m, e := s.scanMessage(rows)
			if e != nil {
				rows.Close()
				return page, e
			}
			page.Messages = append(page.Messages, m)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return page, err
		}
	} else {
		// Legacy SQLite dates have multiple timezone/precision representations.
		// Text ordering (or julianday's rounded fractions) changes results. Sort
		// only ID/time keys in Go, then fetch metadata for the selected IDs.
		type key struct {
			id   string
			date time.Time
		}
		var keys []key
		cols := "id,internal_date"
		if mapi {
			cols += ",flags"
		}
		rows, e := tx.QueryContext(ctx, "SELECT "+cols+" FROM messages WHERE mailbox_id=?", mailbox)
		if e != nil {
			return page, e
		}
		for rows.Next() {
			var k key
			if mapi {
				var flags string
				e = rows.Scan(&k.id, sqlTime{&k.date}, &flags)
				if e == nil && HasFlag(flags, "\\Deleted") {
					continue
				}
			} else {
				e = rows.Scan(&k.id, sqlTime{&k.date})
			}
			if e != nil {
				rows.Close()
				return page, e
			}
			keys = append(keys, k)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return page, err
		}
		sort.Slice(keys, func(i, j int) bool {
			a, b := keys[i], keys[j]
			if a.date.Equal(b.date) {
				if ascending {
					return a.id < b.id
				}
				return a.id > b.id
			}
			if ascending {
				return a.date.Before(b.date)
			}
			return a.date.After(b.date)
		})
		page.Total = len(keys)
		page.Offset = min(offset, page.Total)
		selected := keys[page.Offset : page.Offset+min(limit, page.Total-page.Offset)]
		if len(selected) > 0 {
			args := []any{mailbox}
			order := make(map[string]int, len(selected))
			for i, k := range selected {
				args = append(args, k.id)
				order[k.id] = i
			}
			query := `SELECT ` + msgCols + ` FROM messages WHERE mailbox_id=? AND id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(selected)), ",") + `)`
			rows, e = tx.QueryContext(ctx, query, args...)
			if e != nil {
				return page, e
			}
			for rows.Next() {
				m, e := s.scanMessage(rows)
				if e != nil {
					rows.Close()
					return page, e
				}
				page.Messages = append(page.Messages, m)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return page, err
			}
			sort.Slice(page.Messages, func(i, j int) bool { return order[page.Messages[i].ID] < order[page.Messages[j].ID] })
		}
	}
	if err = tx.Commit(); err != nil {
		return MessagePage{}, err
	}
	return page, nil
}
