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
	if _, _, ok := s.mailSnapshot("0"); ok {
		t.Fatal("expired cursor accepted")
	}
	prior, _, ok := s.mailSnapshot("1")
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

func TestEWSFolderRecoveryResumeAndNotifications(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	folder, err := st.EnsureMailbox(ctx, u.ID, "Archive", "")
	if err != nil {
		t.Fatal(err)
	}
	for range 16 {
		path, size, e := eas.ms.Deliver(u.Email, "Archive", []byte("Subject: recovery\r\n\r\nbody"))
		if e != nil {
			t.Fatal(e)
		}
		if _, e = st.InsertMessage(ctx, &storage.Message{MailboxID: folder.ID, FilePath: path, Size: size, InternalDate: time.Now()}); e != nil {
			t.Fatal(e)
		}
	}
	page := func(token string, limit int) (string, string) {
		t.Helper()
		body := fmt.Sprintf(`<SyncFolderItems><ItemShape><BaseShape>IdOnly</BaseShape></ItemShape><SyncFolderId><FolderId Id="%s"/></SyncFolderId><SyncState>%s</SyncState><MaxChangesReturned>%d</MaxChangesReturned></SyncFolderItems>`, folder.ID, token, limit)
		r, e := h.syncEWSItems(ctx, u, body)
		k := extractTag(r, "SyncState")
		if e != nil || k == "" {
			t.Fatalf("invalid response: %s %v", r, e)
		}
		return k, r
	}
	sub := &ewsSubscription{All: true, Events: map[string]bool{"ModifiedEvent": true, "NewMailEvent": true, "CreatedEvent": true}}
	snapshot := func() map[string]ewsNotificationObject {
		t.Helper()
		s, e := h.notificationSnapshot(ctx, u, sub)
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	sub.Objects = snapshot()
	key, _ := page("", 20)
	client, _, _ := strings.Cut(key, "/")
	state := func() collectionState {
		t.Helper()
		s, e := loadCollectionState(ctx, st, u.ID, client, folder.ID)
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	original := state()
	oldFirst, _ := page("", 1)
	if _, err = st.ScheduleEWSFolderRecovery(ctx, u.ID, folder.ID); err != nil {
		t.Fatal(err)
	}
	events, _ := notificationChanges(sub, snapshot())
	if strings.Count(events, "<t:ModifiedEvent>") != 1 || !strings.Contains(events, `<t:FolderId Id="`+folder.ID+`"`) || strings.Contains(events, "<t:ItemId") {
		t.Fatalf("expected just one folder event: %s", events)
	}
	if repeated, _ := notificationChanges(sub, snapshot()); repeated != "" {
		t.Fatal("repeated notification", repeated)
	}
	var durable string
	for i := 0; i < 4; i++ {
		var r string
		key, r = page(key, 1)
		if strings.Count(r, "<t:Update>") != 1 || strings.Contains(r, "<t:Create>") {
			t.Fatal(r)
		}
		got := state()
		if !maps.Equal(got.Items, original.Items) || len(got.MailHistory[0].Before) != 0 {
			t.Fatal("refresh must reuse the original snapshot")
		}
		if i == 0 {
			durable = key
		}
	}
	h = &ewsHandler{store: st, ms: eas.ms}
	end, r := page(durable, 30)
	if strings.Count(r, "<t:Update>") != 15 {
		t.Fatal("lost refresh boundary when resuming older cursor", r)
	}
	if idle, _ := page(end, 30); idle != end {
		t.Fatal("finished recovery restarted")
	}
	// Clients starting after the request must not repeat their first page.
	fresh, _ := page("", 1)
	_, r = page(fresh, 30)
	if strings.Count(r, "<t:Create>") != 15 || strings.Contains(r, "<t:Update>") {
		t.Fatal("duplicate initial items", r)
	}
	_, r = page(oldFirst, 30)
	if strings.Count(r, "<t:Create>") != 15 || strings.Count(r, "<t:Update>") != 1 {
		t.Fatal("pre-recovery first page lost", r)
	}
}

func TestRefreshPageMergesChangesBeforeBoundary(t *testing.T) {
	old := map[string]string{"a": "deleted", "b": "old", "c": "same", "d": "same"}
	current := map[string]string{"b": "updated", "c": "same", "d": "same", "e": "new"}
	after := "c"
	ids, next, more := diffItemPage(old, current, 2, &after)
	if !more || strings.Join(ids, ",") != "a,b" {
		t.Fatalf("first page %v", ids)
	}
	ids, next, more = diffItemPage(next, current, 2, &after)
	if more || strings.Join(ids, ",") != "d,e" || !maps.Equal(next, current) {
		t.Fatalf("last page %v", ids)
	}
}
