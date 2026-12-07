// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

// Existing objects retain their original hashed IDs. Allocate offline IDs from
// the high end of the replica's 48-bit address space.
const firstMAPIReplicaKey = 0xff0000000000

type MAPIReplicaObject struct {
	Key       uint64
	SourceKey uint64
	Kind      string
	ID        string
	Active    bool
}

type MAPIReplicaImport struct {
	User, Kind, ID, Scope, VersionID string
	Key                              uint64
	SourceKey                        uint64
	Lineage                          []byte
	Read                             bool
}

func (s *Store) ReserveMAPIReplicaIDs(ctx context.Context, user string, count uint32) (uint64, error) {
	if count == 0 {
		return 0, ErrUnauthorized
	}
	var last uint64
	err := s.db.QueryRowContext(ctx, s.rebind(`INSERT INTO mapi_replica_allocations(user_id,last_key) VALUES(?,?)
		ON CONFLICT(user_id) DO UPDATE SET last_key=mapi_replica_allocations.last_key+?
		WHERE mapi_replica_allocations.last_key<=? RETURNING last_key`), user,
		firstMAPIReplicaKey-1+uint64(count), int64(count), int64((1<<48)-1-uint64(count))).Scan(&last)
	if err != nil {
		return 0, mapErr(err)
	}
	return last - uint64(count) + 1, nil
}

func (s *Store) MAPIReplicaKeyAllocated(ctx context.Context, user string, key uint64) (bool, error) {
	if key < firstMAPIReplicaKey || key >= 1<<48 {
		return false, nil
	}
	return s.mapiReplicaAvailable(ctx, s.db, user, key)

}

func (s *Store) MAPIReplicaObject(ctx context.Context, user string, key uint64) (MAPIReplicaObject, error) {
	var object MAPIReplicaObject
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT object_key,kind,native_id,active,source_key FROM mapi_replica_objects
		WHERE user_id=? AND object_key=?`), user, key).Scan(&object.Key, &object.Kind, &object.ID, &object.Active, &object.SourceKey)
	return object, mapErr(err)
}

func (s *Store) MAPIReplicaActive(ctx context.Context, user, kind string) (map[string]uint64, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT native_id,object_key FROM mapi_replica_objects
		WHERE user_id=? AND kind=? AND active`), user, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]uint64)
	for rows.Next() {
		var id string
		var key uint64
		if err := rows.Scan(&id, &key); err != nil {
			return nil, err
		}
		result[id] = key
	}
	return result, rows.Err()
}

type mapiReplicaImportContext struct{}

func WithMAPIReplicaImport(ctx context.Context, receipt MAPIReplicaImport) context.Context {
	return context.WithValue(ctx, mapiReplicaImportContext{}, receipt)
}

func (s *Store) recordMAPIReplicaTx(ctx context.Context, tx *sql.Tx, id, revision string) error {
	receipt, ok := ctx.Value(mapiReplicaImportContext{}).(MAPIReplicaImport)
	if !ok {
		return nil
	}
	if receipt.ID != id {
		return ErrMessageChanged
	}
	if s.dialect == DialectPostgres {
		var locked uint64
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT last_key FROM mapi_replica_allocations
			WHERE user_id=? FOR UPDATE`), receipt.User).Scan(&locked); err != nil {
			return mapErr(err)
		}
	}
	available, err := s.mapiReplicaAvailable(ctx, tx, receipt.User, receipt.Key)
	if err != nil {
		return err
	}
	if !available {
		return ErrUnauthorized
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE mapi_replica_objects SET active=FALSE
		WHERE user_id=? AND kind=? AND native_id=? AND active`), receipt.User, receipt.Kind, id); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO mapi_replica_objects(user_id,object_key,kind,native_id,source_key)
		VALUES(?,?,?,?,?) ON CONFLICT(user_id,object_key) DO NOTHING`), receipt.User, receipt.Key, receipt.Kind, id, receipt.SourceKey)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrMessageChanged
	}
	var next uint64
	err = tx.QueryRowContext(ctx, s.rebind(`INSERT INTO mapi_sync_counters(user_id,last_counter) VALUES(?,2)
		ON CONFLICT(user_id) DO UPDATE SET last_counter=mapi_sync_counters.last_counter+2
		WHERE mapi_sync_counters.last_counter<=281474976710653 RETURNING last_counter`), receipt.User).Scan(&next)
	if err != nil {
		return mapErr(err)
	}
	versionID := receipt.VersionID
	if versionID == "" {
		versionID = id
	}
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO mapi_sync_versions(user_id,scope,object_id,object_key,revision,
		content_counter,read_state,read_counter,lineage) VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(user_id,scope,object_id) DO UPDATE SET object_key=excluded.object_key,
		revision=excluded.revision,content_counter=excluded.content_counter,read_state=excluded.read_state,
		read_counter=excluded.read_counter,lineage=excluded.lineage`), receipt.User, receipt.Scope, versionID, receipt.Key,
		revision, next-1, receipt.Read, next, receipt.Lineage)
	return err
}

// MAPIMessageRevision separates receipt/read changes from content changes.
func MAPIMessageRevision(message *Message) string {
	snapshot := *message
	var flags []string
	for _, flag := range strings.Fields(snapshot.Flags) {
		if !strings.EqualFold(flag, `\Seen`) {
			flags = append(flags, flag)
		}
	}
	slices.Sort(flags)
	snapshot.Flags = strings.Join(flags, " ")
	encoded, _ := json.Marshal(snapshot)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (s *Store) createMAPIReplicaAddress(ctx context.Context, object *AddressObject) (*AddressObject, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO address_objects(id,addressbook_id,uid,href_name,etag,data,size,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`), object.ID, object.AddressBookID, object.UID, object.HrefName,
		object.ETag, object.Data, object.Size, object.UpdatedAt)
	if err != nil {
		return nil, mapErr(err)
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE addressbooks SET ctag=? WHERE id=?`), newCTag(), object.AddressBookID); err != nil {
		return nil, err
	}
	if err := s.recordMAPIReplicaTx(ctx, tx, object.ID, object.ETag); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return object, nil
}

type MAPIReplicaRange struct{ First, Last uint64 }

type mapiReplicaQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Store) mapiReplicaAvailable(ctx context.Context, db mapiReplicaQuery, user string, key uint64) (bool, error) {
	var available bool
	err := db.QueryRowContext(ctx, s.rebind(`SELECT EXISTS (
		SELECT 1 FROM mapi_replica_allocations AS a WHERE a.user_id=? AND a.last_key>=?
		AND NOT EXISTS (SELECT 1 FROM mapi_replica_discarded AS d
		WHERE d.user_id=a.user_id AND d.first_key<=? AND d.last_key>=?))`), user, key, key, key).Scan(&available)
	return key >= firstMAPIReplicaKey && available, err
}

// DiscardMAPIReplicaRanges retires only client-owned reserved IDs. Existing
// native objects and their bindings are unaffected by the notification.
func (s *Store) DiscardMAPIReplicaRanges(ctx context.Context, user string, ranges []MAPIReplicaRange) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var allocated uint64
	if err := tx.QueryRowContext(ctx, s.rebind(`UPDATE mapi_replica_allocations SET last_key=last_key
		WHERE user_id=? RETURNING last_key`), user).Scan(&allocated); err != nil {
		return mapErr(err)
	}
	for _, span := range ranges {
		if span.First < firstMAPIReplicaKey || span.First > span.Last || span.Last > allocated {
			return ErrUnauthorized
		}
		var first, last uint64
		query := s.rebind(`SELECT COALESCE(MIN(first_key),?), COALESCE(MAX(last_key),?) FROM mapi_replica_discarded
			WHERE user_id=? AND first_key<=? AND last_key>=?`)
		if err := tx.QueryRowContext(ctx, query, span.First, span.Last, user, span.Last+1, span.First-1).
			Scan(&first, &last); err != nil {
			return err
		}
		query = s.rebind(`DELETE FROM mapi_replica_discarded WHERE user_id=? AND first_key<=? AND last_key>=?`)
		if _, err := tx.ExecContext(ctx, query, user, span.Last+1, span.First-1); err != nil {
			return err
		}
		query = s.rebind(`INSERT INTO mapi_replica_discarded(user_id,first_key,last_key) VALUES(?,?,?)`)
		if _, err := tx.ExecContext(ctx, query, user, min(first, span.First), max(last, span.Last)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
