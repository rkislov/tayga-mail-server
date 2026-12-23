// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage/migrations"
)

func TestMAPICalendarStatusMigration(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	name := "142_mapi_calendar_status." + f.s.DialectName() + ".sql"
	script, err := migrations.FS.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err = execScript(ctx, f.s.db, strings.SplitN(string(script), "-- +goose Down", 2)[1]); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.db.ExecContext(ctx, f.s.rebind("DELETE FROM schema_migrations WHERE version=?"), strings.TrimSuffix(name, ".sql")); err != nil {
		t.Fatal(err)
	}
	old, err := f.s.UpsertCalendarObject(ctx, f.event(t, "existing", 14, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err = applyMigration(ctx, f.s.db, f.s.dialect, name); err != nil {
		t.Fatal(err)
	}
	read := func(id string, want uint64) time.Time {
		t.Helper()
		stamp, n, err := f.s.MAPICalendarStatus(ctx, f.user.ID, id)
		if err != nil || n != want || stamp.IsZero() {
			t.Fatalf("status %v, deleted %d, want %d, error %v", stamp, n, want, err)
		}
		return stamp
	}
	if _, _, err := f.s.MAPICalendarStatus(ctx, NewID(), f.cal.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign calendar: %v", err)
	}
	before := read(f.cal.ID, 0)
	tx, err := f.s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, f.s.rebind("DELETE FROM calendar_objects WHERE id=?"), old.ID); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if !read(f.cal.ID, 0).Equal(before) {
		t.Fatal("rolled back change leaked")
	}
	other, err := f.s.EnsureCalendar(ctx, f.user.ID, "second", "Other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.MoveCalendarObject(ctx, f.user.ID, old.ID, f.cal.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	if !read(f.cal.ID, 1).After(before) {
		t.Fatal("move did not change source status")
	}
	dest := read(other.ID, 0)
	if err = f.s.DeleteCalendarObject(ctx, other.ID, old.HrefName); err != nil {
		t.Fatal(err)
	}
	if !read(other.ID, 1).After(dest) {
		t.Fatal("deletion did not change destination status")
	}
	read(f.cal.ID, 1)
}
