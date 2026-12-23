// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage/migrations"
)

func TestMAPIMailboxStatusMigration(t *testing.T) {
	f := newBookingFixture(t)
	s, ctx := f.s, t.Context()
	name := "143_mapi_mailbox_status." + s.DialectName() + ".sql"
	script, err := migrations.FS.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err = execScript(ctx, s.db, strings.SplitN(string(script), "-- +goose Down", 2)[1]); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.ExecContext(ctx, s.rebind("DELETE FROM schema_migrations WHERE version=?"), strings.TrimSuffix(name, ".sql")); err != nil {
		t.Fatal(err)
	}
	inbox, err := s.EnsureMailbox(ctx, f.user.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := s.InsertMessage(ctx, &Message{MailboxID: inbox.ID, FilePath: "existing"})
	if err != nil {
		t.Fatal(err)
	}
	if err = applyMigration(ctx, s.db, s.dialect, name); err != nil {
		t.Fatal(err)
	}
	read := func(id string, want uint64) time.Time {
		t.Helper()
		stamp, deleted, err := s.MAPIMailboxStatus(ctx, f.user.ID, id)
		if err != nil || stamp.IsZero() || deleted != want {
			t.Fatalf("mail status %v, deleted %d, want %d, error %v", stamp, deleted, want, err)
		}
		return stamp
	}
	before := read(inbox.ID, 0)
	if _, _, err := s.MAPIMailboxStatus(ctx, NewID(), inbox.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign folder: %v", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, s.rebind("DELETE FROM messages WHERE id=?"), msg.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if !read(inbox.ID, 0).Equal(before) {
		t.Fatal("rolled back deletion leaked")
	}
	for i := range 2 {
		if err = s.UpdateMessageFlags(ctx, msg.ID, `\Seen \Deleted`); err != nil {
			t.Fatal(err)
		}
		now := read(inbox.ID, 0)
		if (i == 0 && !now.After(before)) || (i == 1 && !now.Equal(before)) {
			t.Fatal("status must advance only on actual flag changes")
		}
		before = now
	}
	other, err := s.EnsureMailbox(ctx, f.user.ID, "second", "")
	if err != nil {
		t.Fatal(err)
	}
	empty := read(other.ID, 0)
	if _, err = s.MoveMessage(ctx, msg.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	moved := read(other.ID, 0)
	if !read(inbox.ID, 1).After(before) || !moved.After(empty) {
		t.Fatal("move must advance both folders")
	}
	if err = s.DeleteMessage(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	if !read(other.ID, 1).After(moved) {
		t.Fatal("deletion did not change destination status")
	}
	read(inbox.ID, 1)
	if err = s.DeleteMailbox(ctx, f.user.ID, other.Name); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, s.rebind("SELECT count(*) FROM mapi_mailbox_status WHERE mailbox_id=?"), other.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("orphaned mailbox status: %d, %v", n, err)
	}
}
