package storage_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestMailboxCountsMatchMessageFlagSemantics(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx := context.Background()
			var st storage.Driver
			if driver == "postgres" {
				st, _ = postgresfixture.Open(t)
			} else {
				var e error
				st, e = storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "counts.db")}})
				if e != nil {
					t.Fatal(e)
				}
				defer st.Close()
			}
			tenant, e := st.CreateTenant(ctx, "counts")
			if e != nil {
				t.Fatal(e)
			}
			domain, e := st.CreateDomain(ctx, tenant.ID, "counts.test")
			if e != nil {
				t.Fatal(e)
			}
			u, e := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "u@counts.test", LocalPart: "u", Enabled: true})
			if e != nil {
				t.Fatal(e)
			}
			var boxes []*storage.Mailbox
			for _, name := range []string{"INBOX", "second", "empty", "excluded"} {
				b, e := st.EnsureMailbox(ctx, u.ID, name, "")
				if e != nil {
					t.Fatal(e)
				}
				boxes = append(boxes, b)
			}
			flags := []string{"", `\Seen`, `\seen`, `\SEEN`, `\SeenExtra`, `prefix\Seen`, `\Flagged \sEeN`, "\\Seen\t\\Answered", "$Custom\u00a0\\Seen\u2003\\Deleted", `\Deleted`, `\Seen \Seen`, "\\ſeen"}
			var first *storage.Message
			for i, f := range flags {
				m, e := st.InsertMessage(ctx, &storage.Message{MailboxID: boxes[0].ID, UID: int64(i + 1), Flags: f, FilePath: "synthetic"})
				if e != nil {
					t.Fatal(e)
				}
				if i == 0 {
					first = m
				}
			}
			for _, box := range boxes[1:] {
				if box.Name == "empty" {
					continue
				}
				if _, e = st.InsertMessage(ctx, &storage.Message{MailboxID: box.ID, UID: 1, FilePath: "synthetic"}); e != nil {
					t.Fatal(e)
				}
			}
			ids := []string{boxes[0].ID, boxes[2].ID}
			for i := 0; i < 1001; i++ {
				ids = append(ids, fmt.Sprintf("absent-%d", i))
			}
			ids = append(ids, boxes[1].ID, boxes[0].ID, "x'); DROP TABLE messages; --")
			reader := st.(storage.MailboxCountsReader)
			check := func() {
				t.Helper()
				got, e := reader.CountMailboxMessages(ctx, ids)
				if e != nil {
					t.Fatal(e)
				}
				if _, leaked := got[boxes[3].ID]; leaked {
					t.Fatal("counts escaped requested mailboxes")
				}
				if len(got) != len(ids)-1 {
					t.Fatalf("duplicate IDs or missing empty values: %d", len(got))
				}
				for _, box := range boxes[:3] {
					all, e := st.ListMessages(ctx, box.ID)
					if e != nil {
						t.Fatal(e)
					}
					want := storage.MailboxMessageCounts{Total: len(all)}
					for _, m := range all {
						if !storage.HasFlag(m.Flags, `\Seen`) {
							want.Unread++
						}
					}
					if got[box.ID] != want {
						t.Fatalf("%s: got %+v want %+v", box.Name, got[box.ID], want)
					}
				}
			}
			check()
			if e = st.UpdateMessageFlags(ctx, first.ID, `\Seen`); e != nil {
				t.Fatal(e)
			}
			check()
			if e = st.DeleteMessage(ctx, first.ID); e != nil {
				t.Fatal(e)
			}
			check()
			empty, e := reader.CountMailboxMessages(ctx, nil)
			if e != nil || len(empty) != 0 {
				t.Fatalf("empty request: %v %v", empty, e)
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if _, e = reader.CountMailboxMessages(cancelled, ids); !errors.Is(e, context.Canceled) {
				t.Fatalf("ignored cancellation: %v", e)
			}
		})
	}
}
