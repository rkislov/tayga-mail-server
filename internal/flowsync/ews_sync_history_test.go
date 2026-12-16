// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestEWSMailResumeAfterClientRestart(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	sent, err := st.EnsureMailbox(ctx, u.ID, "Sent", "")
	if err != nil {
		t.Fatal(err)
	}
	trash, err := st.EnsureMailbox(ctx, u.ID, "Trash", "")
	if err != nil {
		t.Fatal(err)
	}
	add := func() string {
		t.Helper()
		path, size, e := eas.ms.Deliver(u.Email, "Sent", []byte("Subject: sync test\r\n\r\nBody"))
		if e != nil {
			t.Fatal(e)
		}
		m, e := st.InsertMessage(ctx, &storage.Message{MailboxID: sent.ID, FilePath: path, Size: size, InternalDate: time.Now()})
		if e != nil {
			t.Fatal(e)
		}
		return m.ID
	}
	sync := func(folder, token string, limit int) string {
		t.Helper()
		body := fmt.Sprintf(`<SyncFolderItems><ItemShape><BaseShape>IdOnly</BaseShape></ItemShape><SyncFolderId><FolderId Id="%s"/></SyncFolderId><SyncState>%s</SyncState><MaxChangesReturned>%d</MaxChangesReturned></SyncFolderItems>`, folder, token, limit)
		r, e := h.syncEWSItems(ctx, u, body)
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	cursor := func(r string) string {
		t.Helper()
		if k := extractTag(r, "SyncState"); k != "" {
			return k
		}
		t.Fatalf("no cursor in %s", r)
		return ""
	}
	poll := func(k string) string { return sync(sent.ID, k, 100) }
	gone, modified := add(), add()
	durable := cursor(poll(""))
	for range 20 {
		if cursor(poll(durable)) != durable {
			t.Fatal("idle poll advanced key")
		}
	}
	created := add()
	k := cursor(poll(durable))
	if e := st.DeleteMessage(ctx, gone); e != nil {
		t.Fatal(e)
	}
	k = cursor(poll(k))
	if e := st.UpdateMessageFlags(ctx, modified, `\Seen`); e != nil {
		t.Fatal(e)
	}
	k = cursor(poll(k))
	// Simulate reopening an older local index and a server restart, with
	// a different page size. No new folder is created and each ID occurs once.
	h = &ewsHandler{store: st, ms: eas.ms}
	resumed := sync(sent.ID, durable, 1)
	if retry := sync(sent.ID, durable, 1); retry != resumed {
		t.Fatal("non-idempotent resume")
	}
	changes := map[string]string{}
	for i := 0; i < 3; i++ {
		doc, e := parseProtocolXML([]byte(resumed))
		if e != nil {
			t.Fatal(e)
		}
		nodes := doc.find("Changes")
		if nodes == nil || len(nodes.Children) != 1 {
			t.Fatalf("expected one change: %s", resumed)
		}
		change := nodes.Children[0]
		changes[nodeAttr(change.find("ItemId"), "Id")] = change.Name.Local
		if i < 2 {
			resumed = sync(sent.ID, cursor(resumed), 1)
		}
	}
	if !maps.Equal(changes, map[string]string{gone: "Delete", modified: "Update", created: "Create"}) {
		t.Fatalf("changes: %v", changes)
	}
	if !strings.Contains(poll(cursor(resumed)), "<m:Changes></m:Changes>") {
		t.Fatal("unexpected repeat changes")
	}
	if !strings.Contains(poll(k), "<m:Changes></m:Changes>") {
		t.Fatal("later cursor lost after resuming old page")
	}
	for _, invalid := range []string{sync(trash.ID, durable, 100), poll(strings.Split(durable, "/")[0] + "/" + storage.NewID()), poll("ews:other/" + strings.Split(durable, "/")[1])} {
		if !strings.Contains(invalid, "ErrorInvalidSyncStateData") {
			t.Fatal("unrecognized cursor accepted")
		}
	}
}

func TestEWSMailHistoryLimits(t *testing.T) {
	s := collectionState{Key: "0", Items: map[string]string{"id": "v0"}}
	for n := 1; n <= ewsHistoryPages+1; n++ {
		next := map[string]string{"id": fmt.Sprint("v", n)}
		s = collectionState{Key: fmt.Sprint(n), Items: next, MailHistory: s.mailHistoryAfter(next)}
	}
	if len(s.MailHistory) != ewsHistoryPages {
		t.Fatal(len(s.MailHistory))
	}
	if _, ok := s.mailSnapshot("0"); ok {
		t.Fatal("expired cursor accepted")
	}
	prior, ok := s.mailSnapshot("1")
	if !ok || prior["id"] != "v1" || s.Items["id"] == "v1" {
		t.Fatal("undo modified current state")
	}
	huge := map[string]string{}
	for i := range ewsHistoryChanges + 1 {
		huge[fmt.Sprint(i)] = "hash"
	}
	if h := s.mailHistoryAfter(huge); len(h) != 0 {
		t.Fatal("oversized history")
	}
}
