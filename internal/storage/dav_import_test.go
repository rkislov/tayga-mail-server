package storage

import (
	"context"
	"strings"
	"testing"
)

func TestDAVReceiptUpgradePreservesLocalObjectsAndRunningJob(t *testing.T) {
	f := newBookingFixture(t)
	ctx := context.Background()
	o := f.event(t, "kept", 4, 0)
	if _, err := f.s.UpsertCalendarObject(ctx, o); err != nil {
		t.Fatal(err)
	}
	book, err := f.s.EnsureAddressBook(ctx, f.user.ID, "default", "Contacts")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.UpsertAddressObject(ctx, &AddressObject{AddressBookID: book.ID, UID: "kept-contact", HrefName: "kept.vcf", Data: "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:kept-contact\r\nFN:Local edit\r\nEND:VCARD\r\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.db.ExecContext(ctx, f.s.rebind(`INSERT INTO migration_jobs(id,user_id,kind,status,copied) VALUES('dav-upgrade',?,'caldav','running',7)`), f.user.ID); err != nil {
		t.Fatal(err)
	}
	version := "091_dav_import_receipts.sqlite"
	if f.s.dialect == DialectPostgres {
		version = "091_dav_import_receipts.postgres"
	}
	if _, err = f.s.db.Exec(`DROP TABLE migration_dav_receipts`); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.db.Exec(f.s.rebind(`DELETE FROM schema_migrations WHERE version=?`), version); err != nil {
		t.Fatal(err)
	}
	f.s.Close()
	if serving, e := OpenExisting(ctx, f.cfg); e == nil {
		serving.Close()
		t.Fatal("serving process upgraded DAV receipt schema")
	}
	driver, err := Open(ctx, f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	st := driver.(*Store)
	kept, err := st.GetCalendarObject(ctx, f.cal.ID, "kept.ics")
	if err != nil || kept.Data != o.Data {
		t.Fatal("upgrade changed local calendar")
	}
	contact, err := st.GetAddressObject(ctx, book.ID, "kept.vcf")
	if err != nil || !strings.Contains(contact.Data, "Local edit") {
		t.Fatal("upgrade changed local contact")
	}
	if _, err = st.db.Exec(`UPDATE migration_jobs SET lease_token='fresh',lease_until=` + st.learningClock() + `+60 WHERE id='dav-upgrade'`); err != nil {
		t.Fatal(err)
	}
	alias := *o
	alias.HrefName = "alias.ics"
	alias.Data = strings.ReplaceAll(o.Data, "Booking", "Remote replacement")
	if copied, e := st.CommitCalDAVImport(ctx, &alias, "dav-upgrade", "fresh", "kept-uid"); e != nil || copied {
		t.Fatalf("existing UID not skipped: %v %v", copied, e)
	}
	var copied, skipped int
	if err = st.db.QueryRow(`SELECT copied,skipped FROM migration_jobs WHERE id='dav-upgrade' AND status='running'`).Scan(&copied, &skipped); err != nil || copied != 7 || skipped != 1 {
		t.Fatalf("upgrade counters: %d %d %v", copied, skipped, err)
	}
	kept, err = st.GetCalendarObject(ctx, f.cal.ID, "kept.ics")
	if err != nil || strings.Contains(kept.Data, "Remote replacement") {
		t.Fatal("skipped import overwrote local changes")
	}
}

func TestDAVImportRollsBackReceiptCountersAndRelatedCalendarWrites(t *testing.T) {
	f := newBookingFixture(t)
	ctx := context.Background()
	insertJob := func(id, kind string) {
		t.Helper()
		_, err := f.s.db.Exec(f.s.rebind(`INSERT INTO migration_jobs(id,user_id,kind,status,lease_token,lease_until) VALUES(?,?,?,'running','fresh',`+f.s.learningClock()+`+60)`), id, f.user.ID, kind)
		if err != nil {
			t.Fatal(err)
		}
	}
	insertJob("calendar-job", "caldav")
	cleanup := failCalendarWrite(t, f.s, "calendar_invites", "INSERT", `NEW.event_uid='rollback'`)
	_, err := f.s.CommitCalDAVImport(ctx, f.event(t, "rollback", 11, 0), "calendar-job", "fresh", "rollback-uid")
	cleanup()
	if err == nil {
		t.Fatal("injected related-calendar failure did not abort import")
	}
	for _, q := range []string{`SELECT count(*) FROM migration_dav_receipts WHERE job_id='calendar-job'`, `SELECT copied FROM migration_jobs WHERE id='calendar-job'`, `SELECT count(*) FROM calendar_objects WHERE uid='rollback'`, `SELECT count(*) FROM calendar_invites WHERE event_uid='rollback'`} {
		var n int
		if err = f.s.db.QueryRow(q).Scan(&n); err != nil || n != 0 {
			t.Fatalf("partial calendar import persisted: %d %v", n, err)
		}
	}
	if copied, e := f.s.CommitCalDAVImport(ctx, f.event(t, "rollback", 11, 0), "calendar-job", "fresh", "rollback-uid"); e != nil || !copied {
		t.Fatalf("rolled-back UID could not retry: %v %v", copied, e)
	}
	var copies int
	if err = f.s.db.QueryRow(`SELECT count(*) FROM calendar_objects WHERE uid='rollback'`).Scan(&copies); err != nil || copies < 2 {
		t.Fatalf("normal calendar resource writes bypassed: %d %v", copies, err)
	}
	insertJob("contact-job", "carddav")
	book, err := f.s.EnsureAddressBook(ctx, f.user.ID, "default", "Contacts")
	if err != nil {
		t.Fatal(err)
	}
	cleanup = failCalendarWrite(t, f.s, "address_objects", "INSERT", `NEW.uid='rollback-contact'`)
	_, err = f.s.CommitCardDAVImport(ctx, &AddressObject{AddressBookID: book.ID, UID: "rollback-contact", HrefName: "one.vcf", Data: "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:rollback-contact\r\nFN:Contact\r\nEND:VCARD\r\n"}, "contact-job", "fresh", "contact-uid")
	cleanup()
	if err == nil {
		t.Fatal("injected contact failure did not abort import")
	}
	for _, q := range []string{`SELECT count(*) FROM migration_dav_receipts WHERE job_id='contact-job'`, `SELECT copied FROM migration_jobs WHERE id='contact-job'`, `SELECT count(*) FROM address_objects WHERE uid='rollback-contact'`} {
		var n int
		if err = f.s.db.QueryRow(q).Scan(&n); err != nil || n != 0 {
			t.Fatalf("partial contact import persisted: %d %v", n, err)
		}
	}
}
