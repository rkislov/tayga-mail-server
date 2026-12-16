// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestEWSArchiveRecipientsInNativeBatch(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	mb, err := st.EnsureMailbox(ctx, u.ID, "Archive", "")
	if err != nil {
		t.Fatal(err)
	}
	var ids string
	for _, recipients := range []string{
		"To: undisclosed-recipients:;\r\nCc: Empty: ;",
		"To: Staff: one@example.org, two@example.org;\r\nCc: copy@example.org",
	} {
		raw := []byte("From: one@example.org, two@example.org\r\nSender: sender@example.org\r\n" + recipients + "\r\nSubject: Archive test\r\n\r\nbody")
		path, size, e := eas.ms.Deliver(u.Email, "Archive", raw)
		if e != nil {
			t.Fatal(e)
		}
		m, e := st.InsertMessage(ctx, &storage.Message{MailboxID: mb.ID, FilePath: path, Size: size, InternalDate: time.Now()})
		if e != nil {
			t.Fatal(e)
		}
		ids += `<ItemId Id="` + m.ID + `"/>`
	}
	request := `<GetItem><ItemShape><BaseShape>IdOnly</BaseShape><AdditionalProperties><FieldURI FieldURI="message:From"/><FieldURI FieldURI="message:Sender"/><FieldURI FieldURI="message:ToRecipients"/><FieldURI FieldURI="message:CcRecipients"/></AdditionalProperties></ItemShape><ItemIds>` + ids + `</ItemIds></GetItem>`
	got, err := h.batchItems(ctx, u, "GetItem", request, h.getItem)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseProtocolXML([]byte(got))
	if err != nil {
		t.Fatal(err)
	}
	messages := doc.find("ResponseMessages").Children
	if len(messages) != 2 {
		t.Fatal(got)
	}
	for i, response := range messages {
		msg := response.find("Message")
		if msg == nil || response.value("ResponseCode") != "NoError" {
			t.Fatal(got)
		}
		if i == 0 && (msg.child("ToRecipients") != nil || msg.child("CcRecipients") != nil) {
			t.Error("empty recipients container")
		}
		if i == 1 && (msg.child("ToRecipients") == nil || len(msg.child("ToRecipients").Children) != 2 || msg.child("CcRecipients") == nil) {
			t.Error("lost valid recipients")
		}
		for _, name := range []string{"From", "Sender"} {
			if n := msg.child(name); n == nil || len(n.Children) != 1 || n.child("Mailbox") == nil {
				t.Errorf("%s must contain exactly one mailbox", name)
			}
		}
		if msg.child("From").child("Mailbox").value("EmailAddress") != "one@example.org" {
			t.Error("incorrect primary author")
		}
	}
}

func TestEWSArchiveFirstPageRecovery(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	mb, err := st.EnsureMailbox(ctx, u.ID, "Archive", "")
	if err != nil {
		t.Fatal(err)
	}
	trash, err := st.EnsureMailbox(ctx, u.ID, "Trash", "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for range 5 {
		path, size, e := eas.ms.Deliver(u.Email, "Archive", []byte("Subject: test\r\n\r\nbody"))
		if e != nil {
			t.Fatal(e)
		}
		m, e := st.InsertMessage(ctx, &storage.Message{MailboxID: mb.ID, FilePath: path, Size: size, InternalDate: time.Now()})
		if e != nil {
			t.Fatal(e)
		}
		want[m.ID] = true
	}
	poll := func(folder, token string) (string, bool) {
		t.Helper()
		trace := &requestTrace{}
		request := `<SyncFolderItems><ItemShape><BaseShape>IdOnly</BaseShape></ItemShape><SyncFolderId><FolderId Id="` + folder + `"/></SyncFolderId><SyncState>` + token + `</SyncState><MaxChangesReturned>2</MaxChangesReturned></SyncFolderItems>`
		r, e := h.syncEWSItems(context.WithValue(ctx, traceKey{}, trace), u, request)
		if e != nil {
			t.Fatal(e)
		}
		return r, trace.EWSFirstPageReused
	}
	empty, _ := poll(trash.ID, "")
	emptyToken := extractTag(empty, "SyncState")
	if _, key, ok := strings.Cut(emptyToken, "/"); !ok || key == "" {
		t.Fatal("empty folder missing initial key")
	}
	if idle, _ := poll(trash.ID, emptyToken); extractTag(idle, "SyncState") != emptyToken {
		t.Fatal("empty folder cursor churn")
	}
	first, reused := poll(mb.ID, "")
	if reused {
		t.Fatal("unexpected reuse")
	}
	again, reused := poll(mb.ID, "")
	if !reused {
		t.Fatal("lost first page created a second checkpoint")
	}
	a, b := extractTag(first, "SyncState"), extractTag(again, "SyncState")
	ac, ak, _ := strings.Cut(a, "/")
	bc, bk, _ := strings.Cut(b, "/")
	if ac == bc || ak == bk || ak == "" || bk == "" {
		t.Fatal("devices share a writable cursor")
	}
	for _, client := range []string{ac, bc} {
		if raw, e := st.GetFlowSyncState(ctx, u.ID, client, mb.ID); e != nil || raw != "" {
			t.Fatal("unacknowledged client persisted")
		}
	}
	for _, test := range []struct{ folder, token string }{{mb.ID, ac + "/" + bk}, {mb.ID, bc + "/" + ak}, {trash.ID, b}, {mb.ID, ac + "/p1.bad.key"}} {
		if r, _ := poll(test.folder, test.token); !strings.Contains(r, "ErrorInvalidSyncStateData") {
			t.Fatal("invalid first page accepted")
		}
	}
	// A restart followed by a deletion must continue from what the client
	// actually saw, not a reconstruction from the current first N IDs.
	h = &ewsHandler{store: st, ms: eas.ms}
	removed := extractAttr(first, "ItemId", "Id")
	if !want[removed] {
		t.Fatal("no first ID")
	}
	if err := st.DeleteMessage(ctx, removed); err != nil {
		t.Fatal(err)
	}
	delete(want, removed)
	changed, reused := poll(mb.ID, "")
	if reused || strings.Contains(changed, removed) {
		t.Fatal("stale first page")
	}
	for _, page := range []string{first, again} {
		have := map[string]bool{}
		for step := 0; ; step++ {
			if step > 4 {
				t.Fatal("sync did not converge")
			}
			doc, e := parseProtocolXML([]byte(page))
			if e != nil || doc.find("Changes") == nil {
				t.Fatal(page)
			}
			for _, c := range doc.find("Changes").Children {
				id := nodeAttr(c.find("ItemId"), "Id")
				switch c.Name.Local {
				case "Create":
					if have[id] {
						t.Fatal("duplicate create")
					}
					have[id] = true
				case "Delete":
					if !have[id] {
						t.Fatal("unseen delete")
					}
					delete(have, id)
				default:
					t.Fatal("unexpected update")
				}
			}
			if extractTag(page, "IncludesLastItemInRange") == "true" {
				break
			}
			k := extractTag(page, "SyncState")
			page, _ = poll(mb.ID, k)
			if retry, _ := poll(mb.ID, k); retry != page {
				t.Fatal("non-idempotent continuation")
			}
		}
		if !maps.Equal(have, want) {
			t.Fatal("missed changes")
		}
	}
}
