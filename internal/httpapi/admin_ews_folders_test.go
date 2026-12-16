// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

func verifyEWSFolderRecovery(t *testing.T, st storage.Driver, ms *mailstore.Store,
	user, other, token, adminToken string, request func(string, string, string, string, int) *httptest.ResponseRecorder, restart func()) {
	ctx := t.Context()
	folder := func(owner, name string) *storage.Mailbox {
		t.Helper()
		box, err := st.EnsureMailbox(ctx, owner, name, "private-path")
		if err != nil {
			t.Fatal(err)
		}
		return box
	}
	archive, inbox, foreign := folder(user, "Archive"), folder(user, "INBOX"), folder(other, "Archive")
	deliver := func(box *storage.Mailbox, subject, flags string) *storage.Message {
		t.Helper()
		path, n, err := ms.Deliver("user@one.test", box.Name, []byte("Subject: "+subject+"\r\n\r\nprivate-body\r\n"))
		if err != nil {
			t.Fatal(err)
		}
		msg, err := st.InsertMessage(ctx, &storage.Message{MailboxID: box.ID, FilePath: path, InternalDate: time.Now().UTC(), Size: n, Flags: flags, Subject: subject})
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	seen := deliver(archive, "private-seen", `\Seen`)
	unread := deliver(archive, "private-unread", "")
	removed := deliver(archive, "private-old", "")
	deliver(inbox, "private-inbox", "")
	syncPage := func(box *storage.Mailbox, state string, limit int) (string, string) {
		t.Helper()
		body := fmt.Sprintf(`<SyncFolderItems><ItemShape><BaseShape>IdOnly</BaseShape></ItemShape><SyncFolderId><FolderId Id="%s"/></SyncFolderId><SyncState>%s</SyncState><MaxChangesReturned>%d</MaxChangesReturned></SyncFolderItems>`, box.ID, state, limit)
		raw := request("POST", "/EWS/Exchange.asmx", token, body, 200).Body.String()
		_, part, ok := strings.Cut(raw, "<m:SyncState>")
		next, _, end := strings.Cut(part, "</m:SyncState>")
		if !ok || !end || next == "" || !strings.Contains(raw, ">NoError<") {
			t.Fatalf("sync failed: %s", raw)
		}
		return next, raw
	}
	first, initial := syncPage(archive, "", 10)
	second, _ := syncPage(archive, "", 10)
	sibling, _ := syncPage(inbox, "", 10)
	if first == second || strings.Count(initial, "<t:Create>") != 3 {
		t.Fatal("missing initial folders or independent clients")
	}
	idle := func(box *storage.Mailbox, state string) {
		t.Helper()
		if after, raw := syncPage(box, state, 10); after != state || !strings.Contains(raw, "<m:Changes></m:Changes>") {
			t.Fatalf("unexpected delta: %s", raw)
		}
	}
	idle(archive, first)
	base := "/api/v1/admin/users/" + user + "/flowsync/folders"
	endpoint := base + "/" + archive.ID + "/recover"
	confirm := func(id string) string { return `{"folder_id":"` + id + `"}` }
	request("GET", base, "", "", 401)
	request("GET", base, token, "", 403)
	request("POST", endpoint, token, confirm(archive.ID), 403)
	request("POST", "/api/v1/admin/users/"+other+"/flowsync/folders/"+foreign.ID+"/recover", adminToken, confirm(foreign.ID), 403)
	request("POST", base+"/"+foreign.ID+"/recover", adminToken, confirm(foreign.ID), 404)
	request("GET", endpoint, adminToken, "", 405)
	for _, bad := range []string{"", confirm(inbox.ID), confirm(archive.ID) + "{}", `{"folder_id":"` + archive.ID + `","force":true}`} {
		request("POST", endpoint, adminToken, bad, 400)
	}
	list := func() storage.EWSRecoveryFolder {
		t.Helper()
		w := request("GET", base, adminToken, "", 200)
		if !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatal("cacheable folder data")
		}
		for _, bad := range []string{"private-", first, second, foreign.ID, seen.FilePath, token} {
			if strings.Contains(w.Body.String(), bad) {
				t.Fatal("private or unrelated data returned")
			}
		}
		var resp struct{ Folders []storage.EWSRecoveryFolder }
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		for _, f := range resp.Folders {
			if f.ID == archive.ID && f.Role == "archive" && f.Total == 3 {
				return f
			}
		}
		t.Fatal("missing archive metadata")
		return storage.EWSRecoveryFolder{}
	}
	if list().RequestedAt != nil {
		t.Fatal("unexpected previous recovery")
	}
	before := folder(user, "Archive")
	w := request("POST", endpoint, adminToken, confirm(archive.ID), 202)
	if !strings.Contains(w.Body.String(), `"scheduled"`) {
		t.Fatal("missing acknowledgement")
	}
	restart()
	request("POST", endpoint, adminToken, confirm(archive.ID), 409)
	after := folder(user, "Archive")
	if f := list(); f.RequestedAt == nil || f.RequestedAt.UnixNano() != after.EWSRecoveryNS || before.UIDNext != after.UIDNext || before.UIDValidity != after.UIDValidity {
		t.Fatal("recovery timestamp or mailbox identity changed unexpectedly")
	}
	idle(inbox, sibling)
	// Real changes interleaved with recovery must retain their own operation type.
	if err := st.DeleteMessage(ctx, removed.ID); err != nil {
		t.Fatal(err)
	}
	created := deliver(archive, "private-new", "")
	for _, key := range []string{first, second} {
		state := key
		var pages string
		for i := 0; i < 2; i++ {
			next, page := syncPage(archive, state, 2)
			diag := request("GET", "/api/v1/admin/users/"+user+"/flowsync", adminToken, "", 200)
			var report struct {
				Events []struct {
					FolderRefresh string `json:"folder_refresh"`
				}
			}
			expected := []string{"page", "last"}[i]
			if err := json.Unmarshal(diag.Body.Bytes(), &report); err != nil || len(report.Events) == 0 || report.Events[0].FolderRefresh != expected {
				t.Fatalf("missing refresh progress %s: %v %+v", expected, err, report)
			}
			if _, retry := syncPage(archive, state, 2); page != retry {
				t.Fatal("replayed page differs")
			}
			if !strings.Contains(page, fmt.Sprintf("<m:IncludesLastItemInRange>%t<", i == 1)) {
				t.Fatal("wrong last page flag")
			}
			pages += page
			state = next
		}
		if strings.Count(pages, "<t:Update>") != 2 || strings.Count(pages, "<t:Delete>") != 1 || strings.Count(pages, "<t:Create>") != 1 {
			t.Fatalf("wrong recovery changes: %s", pages)
		}
		for _, m := range []*storage.Message{seen, unread, removed, created} {
			if strings.Count(pages, m.ID) != 1 {
				t.Fatalf("expected one change per message: %s", pages)
			}
		}
		idle(archive, state)
	}
	for _, m := range []*storage.Message{seen, unread} {
		got, err := st.GetMessageByID(ctx, m.ID)
		if err != nil || got.UID != m.UID || got.Flags != m.Flags {
			t.Fatal("server message changed", err)
		}
	}
	_, fresh := syncPage(archive, "", 10)
	if strings.Count(fresh, "<t:Create>") != 3 || strings.Contains(fresh, "<t:Update>") {
		t.Fatal("new client should see only creates")
	}
	idle(inbox, sibling)
}
