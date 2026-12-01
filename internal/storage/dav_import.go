package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type davImportKey struct{}
type davImport struct{ job, token, key, kind string }

var errDAVImportSkipped = errors.New("DAV import UID already exists locally")
var ErrImportHref = errors.New("import destination href belongs to another UID")

// prepareDAVImportTx locks the job lease and binds the destination collection
// to its user. Receipt and counters roll back together with the object write.
func (s *Store) prepareDAVImportTx(ctx context.Context, tx *sql.Tx, lease davImport, collection, uid, href string) (bool, error) {
	if lease.token == "" || lease.key == "" || uid == "" {
		return false, ErrImportLease
	}
	q := `SELECT user_id FROM migration_jobs WHERE id=? AND kind=? AND status='running' AND lease_token=? AND lease_until>` + s.learningClock()
	if s.dialect == DialectPostgres {
		q += ` FOR UPDATE`
	}
	var owner string
	if err := tx.QueryRowContext(ctx, s.rebind(q), lease.job, lease.kind, lease.token).Scan(&owner); errors.Is(err, sql.ErrNoRows) {
		return false, ErrImportLease
	} else if err != nil {
		return false, err
	}
	table, objects, fk := "calendars", "calendar_objects", "calendar_id"
	if lease.kind == "carddav" {
		table, objects, fk = "addressbooks", "address_objects", "addressbook_id"
	} else if lease.kind != "caldav" {
		return false, ErrImportLease
	}
	var user string
	q = `SELECT user_id FROM ` + table + ` WHERE id=?`
	if s.dialect == DialectPostgres {
		q += ` FOR UPDATE`
	}
	if err := tx.QueryRowContext(ctx, s.rebind(q), collection).Scan(&user); err != nil {
		return false, mapErr(err)
	}
	if user != owner {
		return false, ErrImportLease
	}
	var one int
	err := tx.QueryRowContext(ctx, s.rebind(`SELECT 1 FROM migration_dav_receipts WHERE job_id=? AND remote_key=?`), lease.job, lease.key).Scan(&one)
	if err == nil {
		return false, ErrImportReceipt
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	err = tx.QueryRowContext(ctx, s.rebind(`SELECT 1 FROM `+objects+` WHERE `+fk+`=? AND uid=?`), collection, uid).Scan(&one)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if !exists {
		err = tx.QueryRowContext(ctx, s.rebind(`SELECT 1 FROM `+objects+` WHERE `+fk+`=? AND href_name=?`), collection, href).Scan(&one)
		if err == nil {
			return false, ErrImportHref
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	disposition, column := "copied", "copied"
	if exists {
		disposition, column = "skipped", "skipped"
	}
	if _, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO migration_dav_receipts(job_id,remote_key,disposition) VALUES(?,?,?)`), lease.job, lease.key, disposition); err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, s.rebind(`UPDATE migration_jobs SET `+column+`=`+column+`+1 WHERE id=? AND lease_token=?`), lease.job, lease.token)
	return exists, err
}

func (s *Store) CommitCalDAVImport(ctx context.Context, o *CalendarObject, job, token, key string) (bool, error) {
	ctx = context.WithValue(ctx, davImportKey{}, davImport{job, token, key, "caldav"})
	_, err := s.UpsertCalendarObject(ctx, o)
	if errors.Is(err, errDAVImportSkipped) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) CommitCardDAVImport(ctx context.Context, o *AddressObject, job, token, key string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	skip, err := s.prepareDAVImportTx(ctx, tx, davImport{job, token, key, "carddav"}, o.AddressBookID, o.UID, o.HrefName)
	if err != nil {
		return false, err
	}
	if skip {
		return false, tx.Commit()
	}
	o.ID = NewID()
	o.UpdatedAt = time.Now().UTC()
	o.ETag = ContentETag(o.Data)
	o.Size = int64(len(o.Data))
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO address_objects(id,addressbook_id,uid,href_name,etag,data,size,updated_at) VALUES(?,?,?,?,?,?,?,?)`), o.ID, o.AddressBookID, o.UID, o.HrefName, o.ETag, o.Data, o.Size, o.UpdatedAt)
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, s.rebind(`UPDATE addressbooks SET ctag=? WHERE id=?`), newCTag(), o.AddressBookID); err != nil {
		return false, err
	}
	err = tx.Commit()
	return err == nil, err
}
