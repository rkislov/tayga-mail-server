// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

// MAPIAssociated is opaque, per-owner folder metadata. It has no MIME
// representation, recipient, transport action or mailbox delivery path.
type MAPIAssociated struct {
	Key, Counter    uint64
	Modified        int64
	Values, Lineage []byte
}

func (s *Store) MAPIAssociatedItems(ctx context.Context, user, scope string, key uint64) ([]MAPIAssociated, error) {
	query := `SELECT a.object_key,v.content_counter,a.modified_ms,a.props,v.lineage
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
		if err := rows.Scan(&a.Key, &a.Counter, &a.Modified, &a.Values, &a.Lineage); err != nil {
			return nil, err
		}
		total += len(a.Values)
		if total > 16<<20 || len(items) >= 512 {
			return nil, errors.New("associated metadata limit exceeded")
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

func (s *Store) SaveMAPIAssociated(ctx context.Context, user, scope, id string, a MAPIAssociated) error {
	if len(a.Values) == 0 || len(a.Values) > 1<<20 || a.Key == 0 {
		return ErrUnauthorized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	digest := sha256.Sum256(a.Values)
	revision := hex.EncodeToString(digest[:])
	if a.Counter == 0 {
		receipt, ok := ctx.Value(mapiReplicaImportContext{}).(MAPIReplicaImport)
		if !ok || receipt.Kind != "associated" || receipt.User != user || receipt.Scope != scope || receipt.Key != a.Key {
			return ErrUnauthorized
		}
		err = s.recordMAPIReplicaTx(ctx, tx, id, revision)
	} else {
		receipt, ok := ctx.Value(mapiSyncImportKey{}).(mapiSyncImport)
		if !ok || receipt.user != user || receipt.scope != scope || receipt.before.Counter != a.Counter {
			return ErrUnauthorized
		}
		err = s.recordMAPISyncImportTx(ctx, tx, id, revision)
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO mapi_associated(user_id,scope,object_key,modified_ms,props)
 VALUES(?,?,?,?,?) ON CONFLICT(user_id,scope,object_key) DO UPDATE SET modified_ms=excluded.modified_ms,props=excluded.props`), user, scope, a.Key, a.Modified, a.Values)
	if err != nil {
		return err
	}
	var count, size int
	if err = tx.QueryRowContext(ctx, s.rebind(`SELECT count(*),sum(length(props)) FROM mapi_associated WHERE user_id=? AND scope=?`), user, scope).Scan(&count, &size); err != nil {
		return err
	}
	if count > 512 || size > 16<<20 {
		return errors.New("associated metadata limit exceeded")
	}
	return tx.Commit()
}
