// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage/migrations"
)

func TestMAPIPIMStatusMigration(t *testing.T) {
	f := newBookingFixture(t)
	s, ctx := f.s, t.Context()
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, s.rebind(query), args...); err != nil {
			t.Fatal(err)
		}
	}
	name := "144_mapi_pim_status." + s.DialectName() + ".sql"
	script, err := migrations.FS.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err = execScript(ctx, s.db, strings.SplitN(string(script), "-- +goose Down", 2)[1]); err != nil {
		t.Fatal(err)
	}
	run("DELETE FROM schema_migrations WHERE version=?", strings.TrimSuffix(name, ".sql"))
	u := f.user.ID
	a, err := s.EnsureNoteFolder(ctx, u, "a", "A")
	if err != nil {
		t.Fatal(err)
	}
	run("INSERT INTO note_items(id,folder_id,user_id) VALUES('sample',?,?)", a.ID, u)
	run("INSERT INTO tasks(id,user_id,title) VALUES('task',?,'example')", u)
	if err = applyMigration(ctx, s.db, s.dialect, name); err != nil {
		t.Fatal(err)
	}
	b, err := s.EnsureNoteFolder(ctx, u, "b", "B")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateUser(ctx, &User{TenantID: f.user.TenantID, DomainID: f.user.DomainID, Email: "peer@example.com", LocalPart: "peer", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	read := func(user, folder string, want uint64) time.Time {
		t.Helper()
		stamp, count, err := s.MAPIPIMStatus(ctx, user, folder)
		if err != nil || count != want || stamp.IsZero() {
			t.Fatalf("stamp=%v deleted=%d want %d err=%v", stamp, count, want, err)
		}
		return stamp
	}
	if _, _, err = s.MAPIPIMStatus(ctx, other.ID, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign collection: %v", err)
	}
	src, dst := read(u, a.ID, 0), read(u, b.ID, 0)
	run("UPDATE note_items SET folder_id=? WHERE id='sample'", b.ID)
	if !read(u, a.ID, 1).After(src) || !read(u, b.ID, 0).After(dst) {
		t.Fatal("note move")
	}
	run("UPDATE note_items SET archived=1 WHERE id='sample'")
	hidden := read(u, b.ID, 1)
	run("DELETE FROM note_items WHERE id='sample'")
	if !hidden.Equal(read(u, b.ID, 1)) {
		t.Fatal("archived note counted twice")
	}
	owner, peer := read(u, "", 0), read(other.ID, "", 0)
	run("UPDATE tasks SET assignee_id=?,assignment_state='pending' WHERE id='task'", other.ID)
	if !read(u, "", 0).After(owner) || !read(other.ID, "", 0).After(peer) {
		t.Fatal("missing assignment")
	}
	run("UPDATE tasks SET assignment_state='accepted',completed=TRUE WHERE id='task'")
	read(other.ID, "", 0)
	run("UPDATE tasks SET assignment_state='declined' WHERE id='task'")
	declined := read(other.ID, "", 1)
	read(u, "", 0)
	run("DELETE FROM tasks WHERE id='task'")
	read(u, "", 1)
	if !declined.Equal(read(other.ID, "", 1)) {
		t.Fatal("private change leaked to former assignee")
	}
}
