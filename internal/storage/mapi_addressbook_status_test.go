// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage/migrations"
)

func TestMAPIAddressBookStatusMigration(t *testing.T) {
	f := newBookingFixture(t)
	s, ctx := f.s, t.Context()
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, s.rebind(query), args...); err != nil {
			t.Fatal(err)
		}
	}
	name := "145_mapi_addressbook_status." + s.DialectName() + ".sql"
	script, err := migrations.FS.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err = execScript(ctx, s.db, strings.SplitN(string(script), "-- +goose Down", 2)[1]); err != nil {
		t.Fatal(err)
	}
	run("DELETE FROM schema_migrations WHERE version=?", strings.TrimSuffix(name, ".sql"))
	u := f.user.ID
	run("INSERT INTO addressbooks(id,user_id,name) VALUES ('a',?,'a')", u)
	run("INSERT INTO address_objects(id,addressbook_id,uid,href_name,etag,data) VALUES ('sample','a','test','item.vcf','1','vcard')")
	if err = applyMigration(ctx, s.db, s.dialect, name); err != nil {
		t.Fatal(err)
	}
	run("INSERT INTO addressbooks(id,user_id,name) VALUES ('b',?,'b')", u)
	other, err := s.CreateUser(ctx, &User{TenantID: f.user.TenantID, DomainID: f.user.DomainID, Email: "peer@example.com", LocalPart: "peer", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	read := func(user, folder string, want uint64) time.Time {
		t.Helper()
		stamp, count, err := s.MAPIAddressBookStatus(ctx, user, folder)
		if err != nil || count != want || stamp.IsZero() {
			t.Fatalf("stamp=%v deleted=%d want %d err=%v", stamp, count, want, err)
		}
		return stamp
	}
	if _, _, err = s.MAPIAddressBookStatus(ctx, other.ID, "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign collection: %v", err)
	}
	start := read(u, "a", 0)
	run("UPDATE address_objects SET etag='1' WHERE id='sample'")
	if !read(u, "a", 0).Equal(start) {
		t.Fatal("no-op changed status")
	}
	run("UPDATE address_objects SET etag='2' WHERE id='sample'")
	src, dst := read(u, "a", 0), read(u, "b", 0)
	if !src.After(start) {
		t.Fatal("contact edit")
	}
	run("UPDATE address_objects SET addressbook_id='b' WHERE id='sample'")
	if !read(u, "a", 1).After(src) || !read(u, "b", 0).After(dst) {
		t.Fatal("contact move")
	}
	run("DELETE FROM address_objects WHERE id='sample'")
	del := read(u, "b", 1)
	run("INSERT INTO address_objects(id,addressbook_id,uid,href_name,etag,data) VALUES ('sample','b','test','item.vcf','1','vcard')")
	if !read(u, "b", 1).After(del) {
		t.Fatal("contact insert")
	}
	run("DELETE FROM addressbooks WHERE id='b'")
	if _, _, err = s.MAPIAddressBookStatus(ctx, u, "b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed book: %v", err)
	}
}
