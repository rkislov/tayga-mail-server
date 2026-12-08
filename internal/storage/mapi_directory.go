// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"maps"
	"slices"
)

func (s *Store) MAPIDirectoryCertificate(ctx context.Context, user string, tag uint32) ([]byte, error) {
	var value []byte
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT value FROM mapi_directory_certificates
		WHERE user_id=? AND property_tag=?`), user, int64(tag)).Scan(&value)
	return value, mapErr(err)
}

func (s *Store) SetMAPIDirectoryCertificates(ctx context.Context, user string, properties map[uint32][]byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, tag := range slices.Sorted(maps.Keys(properties)) {
		value := properties[tag]
		if value == nil {
			_, err = tx.ExecContext(ctx, s.rebind(`DELETE FROM mapi_directory_certificates WHERE user_id=? AND property_tag=?`), user, int64(tag))
		} else {
			_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO mapi_directory_certificates(user_id,property_tag,value)
				VALUES(?,?,?) ON CONFLICT(user_id,property_tag) DO UPDATE SET value=excluded.value`), user, int64(tag), value)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetMAPIPublicDelegates changes only Outlook's send-on-behalf link. Other
// delegate permissions can be changed concurrently through the web UI or EWS.
func (s *Store) SetMAPIPublicDelegates(ctx context.Context, owner *User, delegates []string, add bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, delegate := range delegates {
		if delegate == owner.ID {
			return ErrUnauthorized
		}
		if add {
			result, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO mailbox_delegates(owner_id,delegate_id,can_send_on_behalf)
				SELECT o.id,d.id,TRUE FROM users o JOIN users d ON d.domain_id=o.domain_id AND d.tenant_id=o.tenant_id
				WHERE o.id=? AND d.id=? AND o.enabled=TRUE AND d.enabled=TRUE AND o.auth_source<>'resource' AND d.auth_source<>'resource'
				ON CONFLICT(owner_id,delegate_id) DO UPDATE SET can_send_on_behalf=TRUE`), owner.ID, delegate)
			if err != nil {
				return err
			}
			changed, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if changed != 1 {
				return ErrUnauthorized
			}
		} else {
			if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE mailbox_delegates SET can_send_on_behalf=FALSE
				WHERE owner_id=? AND delegate_id=?`), owner.ID, delegate); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM mailbox_delegates WHERE owner_id=? AND delegate_id=?
				AND NOT (can_read OR can_send_as OR can_send_on_behalf OR can_read_calendar OR can_manage_calendar
					OR can_respond_invites OR can_manage_mail OR ews_receive_meetings)
				AND ews_inbox_permission IN ('','None') AND ews_calendar_permission IN ('','None')`), owner.ID, delegate); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
