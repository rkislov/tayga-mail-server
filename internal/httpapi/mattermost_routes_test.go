package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/settings"
)

func TestOnlyMattermostChatRoutes(t *testing.T) {
	f := newFileFixture(t)
	channel := chatOfficeChannel(t, f)
	created := f.call(0, "POST", "/api/v4/posts", `{"channel_id":"`+channel+`","message":"hello"}`, http.StatusCreated)
	var post struct{ ID string }
	if err := json.Unmarshal(created.Body.Bytes(), &post); err != nil || post.ID == "" {
		t.Fatalf("create Mattermost post: %v", err)
	}
	read := f.call(1, "GET", "/api/v4/posts/"+post.ID, "", http.StatusOK)
	var received struct{ ID, Message string }
	if err := json.Unmarshal(read.Body.Bytes(), &received); err != nil || received.ID != post.ID || received.Message != "hello" {
		t.Fatalf("read Mattermost post: %v", err)
	}

	for _, enabled := range []bool{true, false} {
		f.s.cfg.Mattermost.Enabled = enabled
		h := f.s.Handler()
		for _, test := range []struct{ method, path string }{
			{"GET", "/xmpp-websocket"},
			{"GET", "/api/v1/chat"}, {"GET", "/api/v1/chat/events"},
			{"POST", "/api/v1/chat/send"}, {"GET", "/api/v1/chat/history"},
			{"GET", "/api/v1/chat/roster"}, {"GET", "/api/v1/chat/rooms/history"},
			{"PUT", "/api/v1/chat/omemo"}, {"GET", "/api/v1/chat/omemo/devices"},
			{"POST", "/api/v1/chat/rooms/omemo"}, {"GET", "/api/v1/admin/bots"},
			{"POST", "/api/v1/bots/xmpp/send"}, {"GET", "/api/v1/me/xmpp-devices"},
			{"POST", "/api/v1/me/xmpp-devices/test"}, {"POST", "/api/v1/chat/upload"},
			{"PUT", "/chat-upload/test"}, {"GET", "/chat-download/test/doc.txt"},
		} {
			r := httptest.NewRequest(test.method, test.path, nil)
			r.Header.Set("Authorization", "Bearer "+f.tokens[0])
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusNotFound || strings.Contains(w.Header().Get("Content-Type"), "text/html") || IsFileServicePath(test.path) {
				t.Errorf("Mattermost enabled=%v: stale route %s %s returned %d (%s)", enabled, test.method, test.path, w.Code, w.Header().Get("Content-Type"))
			}
		}
	}
}

func TestLegacyChatSettingsHiddenFromHTTP(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.HTTP.Admins = []string{"owner@example.com"}
	f.s.cfg.FlowSync.Enabled = false
	f.s.cfg.Mailstore.Root = f.s.ms.Root
	ctx := context.Background()
	const previous = `{"enabled":true,"components":[{"secret":"test-retired-secret"}]}`
	if err := f.s.store.PutSetting(ctx, "xmpp", previous); err != nil {
		t.Fatal(err)
	}
	f.s.hub = settings.NewHub(f.s.store, f.s.cfg)
	if err := f.s.hub.Load(ctx); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/admin/settings", "/api/v1/admin/tenant", "/api/v1/admin/domains"} {
		w := f.call(0, "GET", path, "", http.StatusOK)
		body := strings.ToLower(w.Body.String())
		if strings.Contains(body, "xmpp") || strings.Contains(body, "test-retired-secret") {
			t.Errorf("%s exposes retired chat configuration", path)
		}
	}
	for _, method := range []string{"GET", "PUT"} {
		w := f.call(0, method, "/api/v1/admin/settings/xmpp", "{}", http.StatusBadRequest)
		if strings.Contains(w.Body.String(), "test-retired-secret") {
			t.Fatal("retired component secret exposed in error response")
		}
	}
	owner, err := f.s.store.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/admin/domains/" + owner.DomainID
	f.call(0, "PATCH", path, `{"xmpp_gal_enabled":true}`, http.StatusBadRequest)
	f.call(0, "PATCH", path, `{"gal_enabled":true}`, http.StatusOK)
	if got, ok, err := f.s.store.GetSetting(ctx, "xmpp"); err != nil || !ok || got != previous {
		t.Fatal("historical settings changed")
	}
}

func TestFormerChatFilesStayInPersonalStorage(t *testing.T) {
	f := newFileFixture(t)
	root, err := f.s.filesRoot(f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "chat")); !os.IsNotExist(err) {
		t.Fatal("opening files should not provision a chat directory")
	}
	dir := filepath.Join(root, "chat", "legacy")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/files/content?path=chat/legacy/note.txt"
	if got := f.call(0, "GET", path, "", http.StatusOK).Body.String(); got != "existing" {
		t.Fatal("owner can no longer read existing files")
	}
	f.call(1, "GET", path+"&owner_id="+f.users[0], "", http.StatusForbidden)
}
