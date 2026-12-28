// SPDX-License-Identifier: Apache-2.0
package storage

import "context"

// CompareMAPILocalProperty serializes competing clients without holding a
// database transaction across Execute requests. A stale snapshot cannot
// silently discard another connection's changes.
func (s *Store) CompareMAPILocalProperty(ctx context.Context, user string, fid uint64, tag uint32, old, value []byte) error {
	if tag < 0x67ed0001 || tag > 0x67ed0004 || len(value) > 2<<20 {
		return ErrUnauthorized
	}
	q := "INSERT INTO mapi_folder_properties(user_id,folder_id,property_tag,value) VALUES(?,?,?,?) ON CONFLICT DO NOTHING"
	args := []any{user, int64(fid), int64(tag), value}
	if old != nil {
		q = "UPDATE mapi_folder_properties SET value=? WHERE user_id=? AND folder_id=? AND property_tag=? AND value=?"
		args = []any{value, user, int64(fid), int64(tag), old}
	}
	res, err := s.db.ExecContext(ctx, s.rebind(q), args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrMessageChanged
	}
	return nil
}

func (s *Store) DeleteMAPISearchFolder(ctx context.Context, user string, fid, parent uint64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, s.rebind("DELETE FROM mapi_private_folders WHERE user_id=? AND folder_id=? AND parent_id=? AND folder_type=2"), user, int64(fid), int64(parent))
	if err != nil {
		return err
	}
	if count, err := res.RowsAffected(); err != nil || count != 1 {
		return ErrNotFound
	}
	if _, err = tx.ExecContext(ctx, s.rebind("DELETE FROM mapi_folder_properties WHERE user_id=? AND folder_id=?"), user, int64(fid)); err != nil {
		return err
	}
	return tx.Commit()
}
