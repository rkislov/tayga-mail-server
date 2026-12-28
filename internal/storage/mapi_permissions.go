// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"strings"
)

type MAPIPermissionChange struct {
	Action       byte
	User, Rights string
}

// ApplyMAPIPermissions only touches direct grants on an owned folder.
// Mailbox delegates, SendAs, and domain permissions are separate objects.
func (s *Store) ApplyMAPIPermissions(ctx context.Context, owner, kind, id string, replace bool, changes []MAPIPermissionChange) error {
	var table, acl, column string
	switch kind {
	case "mail":
		table, acl, column = "mailboxes", "mailbox_acl", "mailbox_id"
	case "calendar":
		table, acl, column = "calendars", "calendar_acl", "calendar_id"
	case "notes":
		table, acl, column = "note_folders", "note_folder_acl", "folder_id"
	default:
		return ErrUnauthorized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Check ownership again at commit time, including a zero-row ReplaceRows.
	// A write lock serializes concurrent ACL replacements on the same folder.
	lock := "UPDATE " + table + " SET id=id WHERE id=? AND user_id=? AND EXISTS (SELECT 1 FROM users WHERE id=? AND enabled=TRUE AND auth_source<>'resource')"
	if kind == "calendar" {
		lock += " AND name<>'personal'"
	}
	res, err := tx.ExecContext(ctx, s.rebind(lock), id, owner, owner)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrUnauthorized
	}
	where := " WHERE " + column + "=?"
	if replace {
		if _, err := tx.ExecContext(ctx, s.rebind("DELETE FROM "+acl+where), id); err != nil {
			return err
		}
	}
	match := where + " AND grantee_user_id=?"
	for _, change := range changes {
		if change.User == owner || replace && change.Action != 1 || change.Action != 1 && change.Action != 2 && change.Action != 4 {
			return ErrUnauthorized
		}
		if change.Action == 4 || change.Rights == "" {
			// A disabled grantee must still be removable by the folder owner.
			if _, err = tx.ExecContext(ctx, s.rebind("DELETE FROM "+acl+match), id, change.User); err != nil {
				return err
			}
			continue
		}
		if !validMAPIRights(kind, change.Rights) {
			return ErrUnauthorized
		}
		var ok bool
		err = tx.QueryRowContext(ctx, s.rebind(`SELECT EXISTS(SELECT 1 FROM users a JOIN users b
 ON a.tenant_id=b.tenant_id AND a.domain_id=b.domain_id
 WHERE a.id=? AND b.id=? AND b.enabled=TRUE AND b.auth_source<>'resource')`), owner, change.User).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return ErrUnauthorized
		}
		if change.Action == 2 {
			// MS-OXCPERM 3.2.5.2: modifying an absent member is a no-op.
			_, err = tx.ExecContext(ctx, s.rebind("UPDATE "+acl+" SET rights=?"+match), change.Rights, id, change.User)
		} else {
			q := "INSERT INTO " + acl + "(" + column + ",grantee_user_id,rights) VALUES(?,?,?) ON CONFLICT(" + column + ",grantee_user_id) DO UPDATE SET rights=excluded.rights"
			_, err = tx.ExecContext(ctx, s.rebind(q), id, change.User, change.Rights)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func validMAPIRights(kind, rights string) bool {
	if kind == "mail" {
		for _, r := range rights {
			if !strings.ContainsRune("lriswtek", r) {
				return false
			}
		}
		return true
	}
	return rights == "read" || rights == "write" || kind == "calendar" && rights == "freebusy"
}
