// SPDX-License-Identifier: Apache-2.0
package storage_test

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestMAPIRevisionPersistence(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			cfg := config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "sync.db")}}
			open := func() *storage.Store {
				t.Helper()
				driver, err := storage.Open(ctx, cfg)
				if err != nil {
					t.Fatal(err)
				}
				return driver.(*storage.Store)
			}
			var store *storage.Store
			if backend == "postgres" {
				driver, _ := postgresfixture.Open(t)
				store = driver.(*storage.Store)
			} else {
				store = open()
				t.Cleanup(func() { _ = store.Close() })
			}
			tenant, err := store.CreateTenant(ctx, "mapi-sync")
			if err != nil {
				t.Fatal(err)
			}
			domain, err := store.CreateDomain(ctx, tenant.ID, "mapi-sync.test")
			if err != nil {
				t.Fatal(err)
			}
			user, err := store.CreateUser(ctx, &storage.User{
				TenantID: tenant.ID, DomainID: domain.ID, Email: "test@mapi-sync.test", LocalPart: "test", Enabled: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			entry := storage.MAPIRevision{ID: "test-id", ObjectKey: 123, Revision: "revision-1"}
			observe := func(scope string, entries ...storage.MAPIRevision) storage.MAPIChangeNumbers {
				t.Helper()
				state, err := store.ObserveMAPIRevisions(ctx, user.ID, scope, entries)
				if err != nil {
					t.Fatal(err)
				}
				return state[entry.ID]
			}
			initial := observe("inbox", entry)
			other := observe("other", entry)
			if initial.Content == 0 || initial.Read <= initial.Content || other.Content <= initial.Read {
				t.Fatalf("unexpected allocation: %+v, %+v", initial, other)
			}
			if backend == "sqlite" {
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
				store = open()
			}
			if unchanged := observe("inbox", entry); unchanged != initial {
				t.Fatalf("unchanged object received new counters %+v", unchanged)
			}
			if found, err := store.MAPISyncObject(ctx, user.ID, "inbox", entry.ObjectKey); err != nil || found != entry.ID {
				t.Fatalf("persistent object lookup = %q, %v", found, err)
			}
			entry.Read = true
			read := observe("inbox", entry)
			if read.Content != initial.Content || read.Read <= other.Read {
				t.Fatalf("read flag affected content revision: %+v", read)
			}
			entry.Revision = "revision-2"
			updated := observe("inbox", entry)
			if updated.Content <= read.Read || updated.Read != read.Read {
				t.Fatalf("update affected the read revision: %+v", updated)
			}
			observe("inbox")
			if _, err := store.MAPISyncObject(ctx, user.ID, "inbox", entry.ObjectKey); err == nil {
				t.Fatal("removed object still resolves in the original scope")
			}
			box, err := store.EnsureMailbox(ctx, user.ID, "INBOX", "")
			if err != nil {
				t.Fatal(err)
			}
			message, err := store.InsertMessage(ctx, &storage.Message{
				MailboxID: box.ID, FilePath: "synthetic", InternalDate: time.Unix(1, 0), Flags: `\Flagged`,
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, actor := range []string{"foreign-actor", user.ID} {
				if err := store.ApplyMAPIReadStates(ctx, actor, box.ID, map[string]bool{message.ID: true}); err != nil {
					t.Fatal(err)
				}
				updated, err := store.GetMessageByID(ctx, message.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !storage.HasFlag(updated.Flags, `\Flagged`) || storage.HasFlag(updated.Flags, `\Seen`) != (actor == user.ID) {
					t.Fatalf("unexpected flags after read-state update for %s: %q", actor, updated.Flags)
				}
			}
			recreated := observe("inbox", entry)
			if recreated.Content <= updated.Content {
				t.Fatalf("recreated object reused an earlier change number: %+v", recreated)
			}
			batch := make([]storage.MAPIRevision, 105)
			for i := range batch {
				batch[i] = storage.MAPIRevision{ID: fmt.Sprint(i), ObjectKey: uint64(i + 1), Revision: "new"}
			}
			storeBatch, err := store.ObserveMAPIRevisions(ctx, user.ID, "batch", batch)
			if err != nil || len(storeBatch) != len(batch) {
				t.Fatalf("batch wrote %d items: %v", len(storeBatch), err)
			}
			observe("batch")
			if _, err := store.MAPISyncObject(ctx, user.ID, "batch", 105); err == nil {
				t.Fatal("last batch of removals was not persisted")
			}
			otherMessage, err := store.InsertMessage(ctx, &storage.Message{
				MailboxID: box.ID, FilePath: "other", InternalDate: time.Unix(1, 0), Flags: `\Draft`,
			})
			if err != nil {
				t.Fatal(err)
			}
			receipt := storage.MAPIRevision{ID: otherMessage.ID, ObjectKey: 1234, Revision: "before"}
			if _, err := store.ObserveMAPIRevisions(ctx, user.ID, "drafts", []storage.MAPIRevision{receipt}); err != nil {
				t.Fatal(err)
			}
			prior, err := store.MAPISyncObserved(ctx, user.ID, "drafts", receipt.ObjectKey)
			if err != nil {
				t.Fatal(err)
			}
			after := *otherMessage
			after.Subject = "new subject"
			wrong := prior
			wrong.Counter++
			rejected := storage.WithMAPISyncImport(ctx, user.ID, "drafts", wrong, []byte{1, 2, 3})
			if err := store.ReplaceDraftRevision(rejected, otherMessage, &after, "wrong"); !errors.Is(err, storage.ErrMessageChanged) {
				t.Fatalf("wrong offline receipt accepted: %v", err)
			}
			unchanged, err := store.GetMessageByID(ctx, otherMessage.ID)
			if err != nil || unchanged.Subject != otherMessage.Subject {
				t.Fatalf("rejected receipt changed native draft: %v, %v", unchanged, err)
			}
			valid := storage.WithMAPISyncImport(ctx, user.ID, "drafts", prior, []byte{1, 2, 3})
			if err := store.ReplaceDraftRevision(valid, otherMessage, &after, "after"); err != nil {
				t.Fatal(err)
			}
			saved, err := store.MAPISyncObserved(ctx, user.ID, "drafts", receipt.ObjectKey)
			if err != nil || saved.Counter <= prior.Counter || saved.Revision != "after" || !bytes.Equal(saved.Lineage, []byte{1, 2, 3}) {
				t.Fatalf("bad durable offline receipt: %+v, %v", saved, err)
			}
			if err := store.DeleteMAPIMessages(ctx, user.ID, box.ID, []*storage.Message{&after, message}, true); !errors.Is(err, storage.ErrMessageChanged) {
				t.Fatalf("batch with stale message flags: %v", err)
			}
			if _, err := store.GetMessageByID(ctx, otherMessage.ID); err != nil {
				t.Fatalf("failed batch dropped earlier message: %v", err)
			}
			if err := store.DeleteMAPIMessages(ctx, user.ID, box.ID, []*storage.Message{&after}, false); err != nil {
				t.Fatal(err)
			}
			soft, err := store.GetMessageByID(ctx, otherMessage.ID)
			if err != nil || !storage.HasFlag(soft.Flags, `\Deleted`) {
				t.Fatalf("soft deletion did not preserve the retained message: %v, %v", soft, err)
			}
		})
	}
}
