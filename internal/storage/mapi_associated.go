// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
)

// MAPIAssociated is opaque, per-owner folder metadata. It has no MIME
// representation, recipient, transport action or mailbox delivery path.
type MAPIAssociated struct {
	Key, Counter    uint64
	Modified        int64
	Initial         bool // Allocation reserves consecutive content and read counters. Later saves replace only the content counter.
	Values, Lineage []byte
	ImportedVersion []byte // Optional client FILETIME and XID, independent of editable properties.
}

// Only property rows use this versioned suffix on the opaque revision.
// The property bag stays readable by older servers. Any ordinary save
// (including after a rollback) replaces the entire revision with a digest.
const associatedImportMarker = ":ics1:"

func (s *Store) MAPIAssociatedItems(ctx context.Context, user, scope string, key uint64) ([]MAPIAssociated, error) {
	query := `SELECT a.object_key,v.content_counter,a.modified_ms,a.props,v.lineage,v.read_counter=v.content_counter+1,v.revision
 FROM mapi_associated a JOIN mapi_sync_versions v
 ON v.user_id=a.user_id AND v.scope=a.scope AND v.object_key=a.object_key
 WHERE a.user_id=? AND a.scope=?`
	args := []any{user, scope}
	if key != 0 {
		query += " AND a.object_key=?"
		args = append(args, key)
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(query+" ORDER BY a.object_key LIMIT 513"), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []MAPIAssociated
	total := 0
	for rows.Next() {
		var a MAPIAssociated
		var revision string
		if err := rows.Scan(&a.Key, &a.Counter, &a.Modified, &a.Values, &a.Lineage, &a.Initial, &revision); err != nil {
			return nil, err
		}
		if _, encoded, ok := strings.Cut(revision, associatedImportMarker); ok {
			if len(encoded) < 50 || len(encoded) > 64 {
				return nil, errors.New("invalid associated revision size")
			}
			a.ImportedVersion, err = hex.DecodeString(encoded)
			if err != nil {
				return nil, err
			}
		}
		total += len(a.Values)
		if total > 16<<20 || len(items) >= 512 {
			return nil, errors.New("associated metadata limit exceeded")
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

func (s *Store) SaveMAPIAssociated(ctx context.Context, user, scope, id string, a MAPIAssociated) (uint64, error) {
	if len(a.Values) == 0 || len(a.Values) > 1<<20 || a.Key == 0 {
		return 0, ErrUnauthorized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	digest := sha256.Sum256(a.Values)
	revision := hex.EncodeToString(digest[:])
	if len(a.ImportedVersion) > 0 {
		if len(a.ImportedVersion) < 25 || len(a.ImportedVersion) > 32 {
			return 0, ErrUnauthorized
		}
		revision += associatedImportMarker + hex.EncodeToString(a.ImportedVersion)
	}
	if a.Counter == 0 {
		receipt, ok := ctx.Value(mapiReplicaImportContext{}).(MAPIReplicaImport)
		if !ok || receipt.Kind != "associated" || receipt.User != user || receipt.Scope != scope || receipt.Key != a.Key {
			return 0, ErrUnauthorized
		}
		err = s.recordMAPIReplicaTx(ctx, tx, id, revision)
	} else {
		receipt, ok := ctx.Value(mapiSyncImportKey{}).(mapiSyncImport)
		if !ok || receipt.user != user || receipt.scope != scope || receipt.before.Counter != a.Counter {
			return 0, ErrUnauthorized
		}
		err = s.recordMAPISyncImportTx(ctx, tx, id, revision)
	}
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO mapi_associated(user_id,scope,object_key,modified_ms,props)
 VALUES(?,?,?,?,?) ON CONFLICT(user_id,scope,object_key) DO UPDATE SET modified_ms=excluded.modified_ms,props=excluded.props`), user, scope, a.Key, a.Modified, a.Values)
	if err != nil {
		return 0, err
	}
	var count, size int
	if err = tx.QueryRowContext(ctx, s.rebind(`SELECT count(*),sum(length(props)) FROM mapi_associated WHERE user_id=? AND scope=?`), user, scope).Scan(&count, &size); err != nil {
		return 0, err
	}
	if count > 512 || size > 16<<20 {
		return 0, errors.New("associated metadata limit exceeded")
	}
	// Read the exact version in this transaction. A later lookup could
	// return a concurrent writer's change key for this response.
	var counter uint64
	if err = tx.QueryRowContext(ctx, s.rebind(`SELECT content_counter FROM mapi_sync_versions
		WHERE user_id=? AND scope=? AND object_id=? AND object_key=?`), user, scope, id, a.Key).Scan(&counter); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return counter, nil
}

// DeleteMAPIPrivateContents removes only normal rows of a non-IPM folder.
// A concurrent edit aborts the whole batch. Keep the replica allocation
// as a tombstone so a later upload cannot reuse the deleted identity.
func (s *Store) DeleteMAPIPrivateContents(ctx context.Context, user, scope string, expected map[uint64]uint64) error {
	return s.deleteMAPIPropertyRows(ctx, user, scope, "sys:", expected)
}
func (s *Store) DeleteMAPIAssociated(ctx context.Context, user, scope string, expected map[uint64]uint64) error {
	return s.deleteMAPIPropertyRows(ctx, user, scope, "fai:", expected)
}
func (s *Store) deleteMAPIPropertyRows(ctx context.Context, user, scope, prefix string, expected map[uint64]uint64) error {
	if user == "" || !strings.HasPrefix(scope, prefix) || len(expected) > 256 {
		return ErrUnauthorized
	}
	if len(expected) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, counter := range expected {
		var id string
		err = tx.QueryRowContext(ctx, s.rebind(`DELETE FROM mapi_sync_versions
			WHERE user_id=? AND scope=? AND object_key=? AND content_counter=? RETURNING object_id`), user, scope, key, counter).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMessageChanged
		}
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM mapi_associated WHERE user_id=? AND scope=? AND object_key=?`), user, scope, key)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ErrMessageChanged
		}
		res, err = tx.ExecContext(ctx, s.rebind(`UPDATE mapi_replica_objects SET active=FALSE
			WHERE user_id=? AND object_key=? AND native_id=? AND kind='associated' AND active`), user, key, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ErrMessageChanged
		}
	}
	return tx.Commit()
}
