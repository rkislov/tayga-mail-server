// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
)

// MAPIRevision describes an object in one complete, scoped listing. Read is
// tracked independently so marking a message as read does not resend its body.
type MAPIRevision struct {
	ID, Revision string
	ObjectKey    uint64
	Read         bool
}

type MAPIChangeNumbers struct {
	Content, Read uint64
}

type mapiStoredRevision struct {
	MAPIRevision
	MAPIChangeNumbers
}

// ObserveMAPIRevisions gives stable, mailbox-wide change numbers to objects
// written through any Tayga protocol. Each comparison and all allocations
// commit together. Client IDSETs are not stored here.
func (s *Store) ObserveMAPIRevisions(ctx context.Context, userID, scope string, listing []MAPIRevision) (map[string]MAPIChangeNumbers, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO mapi_sync_counters(user_id,last_counter)
		VALUES(?,0) ON CONFLICT(user_id) DO NOTHING`), userID); err != nil {
		return nil, err
	}
	lock := `SELECT last_counter FROM mapi_sync_counters WHERE user_id=?`
	if s.dialect == DialectPostgres {
		lock += " FOR UPDATE"
	}
	var last uint64
	if err := tx.QueryRowContext(ctx, s.rebind(lock), userID).Scan(&last); err != nil {
		return nil, err
	}
	initial := last
	previous := make(map[string]mapiStoredRevision, len(listing))
	rows, err := tx.QueryContext(ctx, s.rebind(`SELECT object_id,object_key,revision,read_state,content_counter,read_counter
		FROM mapi_sync_versions WHERE user_id=? AND scope=?`), userID, scope)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var row mapiStoredRevision
		if err := rows.Scan(&row.ID, &row.ObjectKey, &row.Revision, &row.MAPIRevision.Read, &row.Content, &row.MAPIChangeNumbers.Read); err != nil {
			rows.Close()
			return nil, err
		}
		previous[row.ID] = row
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	result := make(map[string]MAPIChangeNumbers, len(listing))
	// Leave room for binds under the SQLite limit on older installations.
	const batchSize = 100
	upserts := make([]any, 0, batchSize*8)
	storeBatch := func() error {
		if len(upserts) == 0 {
			return nil
		}
		tuples := strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?),", len(upserts)/8), ",")
		q := s.rebind(`INSERT INTO mapi_sync_versions(user_id,scope,object_id,object_key,revision,read_state,content_counter,read_counter)
			VALUES ` + tuples + ` ON CONFLICT(user_id,scope,object_id) DO UPDATE SET
			object_key=excluded.object_key,revision=excluded.revision,read_state=excluded.read_state,
			content_counter=excluded.content_counter,read_counter=excluded.read_counter`)
		_, err := tx.ExecContext(ctx, q, upserts...)
		upserts = upserts[:0]
		return err
	}
	for _, current := range listing {
		if _, duplicate := result[current.ID]; duplicate {
			return nil, errors.New("duplicate object in MAPI synchronization scope")
		}
		saved, known := previous[current.ID]
		numbers := saved.MAPIChangeNumbers
		if !known || saved.Revision != current.Revision || saved.ObjectKey != current.ObjectKey {
			last++
			numbers.Content = last
		}
		if !known || saved.MAPIRevision.Read != current.Read {
			last++
			numbers.Read = last
		}
		if last >= 1<<48 {
			return nil, errors.New("MAPI change counter exhausted")
		}
		if numbers != saved.MAPIChangeNumbers {
			upserts = append(upserts, userID, scope, current.ID, current.ObjectKey, current.Revision, current.Read, numbers.Content, numbers.Read)
			if len(upserts) == cap(upserts) {
				if err := storeBatch(); err != nil {
					return nil, err
				}
			}
		}
		result[current.ID] = numbers
		delete(previous, current.ID)
	}
	if err := storeBatch(); err != nil {
		return nil, err
	}

	// IdsetGiven yields deletions even when the observation log has already
	// dropped the corresponding objects.
	removed := slices.Collect(maps.Keys(previous))
	for offset := 0; offset < len(removed); offset += batchSize {
		batch := removed[offset:min(offset+batchSize, len(removed))]
		args := make([]any, 0, len(batch)+2)
		args = append(args, userID, scope)
		for _, id := range batch {
			args = append(args, id)
		}
		in := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		q := s.rebind(`DELETE FROM mapi_sync_versions WHERE user_id=? AND scope=? AND object_id IN (` + in + `)`)
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return nil, err
		}
	}
	if last != initial {
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE mapi_sync_counters SET last_counter=? WHERE user_id=?`), last, userID); err != nil {
			return nil, err
		}
	}
	return result, tx.Commit()
}

// MAPISyncObject resolves a previously synchronized object across connections.
func (s *Store) MAPISyncObject(ctx context.Context, userID, scope string, key uint64) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT object_id FROM mapi_sync_versions
		WHERE user_id=? AND scope=? AND object_key=?`), userID, scope, key).Scan(&id)
	return id, mapErr(err)
}

// ApplyMAPIReadStates changes only \Seen in the actor's current mailbox.
// In particular an ID for a message moved after the listing cannot affect
// the message in its new folder.
func (s *Store) ApplyMAPIReadStates(ctx context.Context, userID, mailboxID string, updates map[string]bool) error {
	if len(updates) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if s.dialect == DialectSQLite {
		// Obtain the write lock before reading flags from the SQLite snapshot.
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE mailboxes SET id=id WHERE id=? AND user_id=?`), mailboxID, userID); err != nil {
			return err
		}
	}
	if err := s.checkMAPIMailAccessTx(ctx, tx, mailboxID, "", "s"); err != nil {
		return err
	}
	list := `SELECT m.flags FROM messages m JOIN mailboxes b ON b.id=m.mailbox_id
		WHERE m.id=? AND b.id=? AND b.user_id=?`
	if s.dialect == DialectPostgres {
		list += " FOR UPDATE OF m, b"
	}
	list = s.rebind(list)
	set := s.rebind(`UPDATE messages SET flags=? WHERE id=? AND mailbox_id=?`)
	ids := slices.Sorted(maps.Keys(updates))
	for _, id := range ids {
		var flags string
		err := tx.QueryRowContext(ctx, list, id, mailboxID, userID).Scan(&flags)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		read := updates[id]
		if HasFlag(flags, `\Seen`) == read {
			continue
		}
		parts := strings.Fields(flags)
		parts = slices.DeleteFunc(parts, func(flag string) bool { return strings.EqualFold(flag, `\Seen`) })
		if read {
			parts = append(parts, `\Seen`)
		}
		if _, err := tx.ExecContext(ctx, set, strings.Join(parts, " "), id, mailboxID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
