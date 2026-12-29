// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"time"
)

func (s *Store) MAPIFolderProperty(ctx context.Context, user string, folder uint64, tag uint32) ([]byte, error) {
	var value []byte
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT value FROM mapi_folder_properties
		WHERE user_id = ? AND folder_id = ? AND property_tag = ?`), user, int64(folder), int64(tag)).Scan(&value)
	return value, mapErr(err)
}

func (s *Store) SetMAPIFolderProperties(ctx context.Context, user string, folder uint64, properties map[uint32][]byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.setMAPIFolderPropertiesTx(ctx, tx, user, folder, properties); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) setMAPIFolderPropertiesTx(ctx context.Context, tx *sql.Tx, user string, folder uint64, properties map[uint32][]byte) error {
	query := s.rebind(`INSERT INTO mapi_folder_properties (user_id, folder_id, property_tag, value)
		VALUES (?, ?, ?, ?) ON CONFLICT (user_id, folder_id, property_tag)
		DO UPDATE SET value = excluded.value`)
	for _, tag := range slices.Sorted(maps.Keys(properties)) {
		if _, err := tx.ExecContext(ctx, query, user, int64(folder), int64(tag), properties[tag]); err != nil {
			return err
		}
	}
	return nil
}

// MAPICalendarStatus reads both hints from a single committed folder state.
// The owner check keeps hidden events in shared calendars out of these counts.
func (s *Store) MAPICalendarStatus(ctx context.Context, user, calendar string) (time.Time, uint64, error) {
	var created time.Time
	var changed int64
	var deleted uint64
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT c.created_at, COALESCE(s.changed_ms,0), COALESCE(s.deleted_total,0)
		FROM calendars c LEFT JOIN mapi_calendar_status s ON s.calendar_id=c.id
		WHERE c.user_id=? AND c.id=?`), user, calendar).Scan(&created, &changed, &deleted)
	if err != nil {
		return time.Time{}, 0, mapErr(err)
	}
	if changed == 0 {
		return created, deleted, nil
	}
	return time.UnixMilli(changed), deleted, nil
}

// MAPIMailboxStatus reads a consistent pair of hints for a private mail folder.
// A real deletion or move out changes deleted_total. An IMAP flag alone does not.
func (s *Store) MAPIMailboxStatus(ctx context.Context, user, mailbox string) (time.Time, uint64, error) {
	var changed int64
	var deleted uint64
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT s.changed_us, s.deleted_total
		FROM mailboxes m JOIN mapi_mailbox_status s ON s.mailbox_id=m.id
		WHERE m.user_id=? AND m.id=?`), user, mailbox).Scan(&changed, &deleted)
	if err != nil {
		return time.Time{}, 0, mapErr(err)
	}
	return time.UnixMicro(changed), deleted, nil
}

// MAPIAssociatedStatus avoids loading the serialized properties just to
// open a table or read the count of private configuration items.
func (s *Store) MAPIAssociatedStatus(ctx context.Context, user, scope string) (int, time.Time, error) {
	var count int
	var last int64
	err := s.db.QueryRowContext(ctx, s.rebind("SELECT count(*),coalesce(max(modified_ms),0) FROM mapi_associated WHERE user_id=? AND scope=?"), user, scope).Scan(&count, &last)
	if err != nil {
		return 0, time.Time{}, mapErr(err)
	}
	if count == 0 {
		return 0, time.Time{}, nil
	}
	return count, time.UnixMilli(last), nil
}

// MAPIAddressBookStatus returns change and deletion hints for a private address book.
func (s *Store) MAPIAddressBookStatus(ctx context.Context, user, addressbook string) (time.Time, uint64, error) {
	var changed int64
	var deleted uint64
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT s.changed_us, s.deleted_total
		FROM addressbooks m JOIN mapi_addressbook_status s ON s.addressbook_id=m.id
		WHERE m.user_id=? AND m.id=?`), user, addressbook).Scan(&changed, &deleted)
	if err != nil {
		return time.Time{}, 0, mapErr(err)
	}
	return time.UnixMicro(changed), deleted, nil
}

// MAPIPIMStatus returns the caller's task list when noteFolder is empty.
// The note branch checks ownership even if the caller has a shared handle.
func (s *Store) MAPIPIMStatus(ctx context.Context, user, noteFolder string) (time.Time, uint64, error) {
	var changed int64
	var deleted uint64
	var row *sql.Row
	if noteFolder == "" {
		row = s.db.QueryRowContext(ctx, s.rebind("SELECT changed_us,deleted_total FROM mapi_task_status WHERE user_id=?"), user)
	} else {
		row = s.db.QueryRowContext(ctx, s.rebind("SELECT s.changed_us,s.deleted_total FROM mapi_note_status s JOIN note_folders f ON s.folder_id=f.id WHERE f.user_id=? AND f.id=?"), user, noteFolder)
	}
	if err := row.Scan(&changed, &deleted); err != nil {
		return time.Time{}, 0, mapErr(err)
	}
	return time.UnixMicro(changed), deleted, nil
}
