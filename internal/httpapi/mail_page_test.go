package httpapi_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/httpapi"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

// Hiding the optional paging capability retains the original full-list path.
type legacyMailPageStore struct{ storage.Driver }

func TestMailPageMatchesLegacyResponse(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	dir := t.TempDir()
	st, err := storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(dir, "page.db")}})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tenant, err := st.CreateTenant(ctx, "page")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := st.CreateDomain(ctx, tenant.ID, "page.test")
	if err != nil {
		t.Fatal(err)
	}
	user, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "user@page.test", LocalPart: "user", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "other@page.test", LocalPart: "other", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	box, err := st.EnsureMailbox(ctx, user.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := st.EnsureMailbox(ctx, other.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 80; i++ {
		flags := ""
		if i%2 == 0 {
			flags = `\Seen`
		}
		if i%3 == 0 {
			flags += ` \Flagged`
		}
		_, err = st.InsertMessage(ctx, &storage.Message{MailboxID: box.ID, UID: int64(i + 1), Subject: []string{"Яблоко", "=?UTF-8?B?0JHQsNC90LDQvQ==?=", "apple"}[i%3], FromAddr: fmt.Sprintf("Sender %d <s@page.test>", i%7), Flags: flags, InternalDate: time.Date(2026, 1, 1, 12, 0, i/3, 0, time.UTC), FilePath: "synthetic"})
		if err != nil {
			t.Fatal(err)
		}
	}
	layer := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
	token, err := layer.Tokens.IssueTokens(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	ms := mailstore.New(filepath.Join(dir, "mail"))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	fast := httpapi.New(cfg, log, st, layer, ms, nil, nil).Handler()
	legacy := httpapi.New(cfg, log, legacyMailPageStore{st}, layer, ms, nil, nil).Handler()
	call := func(h http.Handler, path, authToken string) (int, string) {
		r := httptest.NewRequest("GET", path, nil)
		if authToken != "" {
			r.Header.Set("Authorization", "Bearer "+authToken)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	for _, query := range []string{"", "?limit=7", "?limit=7&offset=7", "?limit=7&offset=79", "?offset=900", "?offset=9223372036854775807", "?sort=date&order=asc&limit=7", "?sort=unknown&filter=unknown", "?sort=subject&order=asc&offset=5", "?sort=from&order=desc", "?filter=unread&limit=7", "?filter=flagged&limit=7", "?filter=attachments", "?limit=-1&offset=-1"} {
		path := "/api/v1/mail/mailboxes/" + box.ID + "/messages" + query
		a, b := call(fast, path, token.AccessToken)
		c, d := call(legacy, path, token.AccessToken)
		if a != 200 || a != c || b != d {
			t.Fatalf("%s: fast %d %s; legacy %d %s", query, a, b, c, d)
		}
	}
	for _, tc := range []struct {
		box, token string
		status     int
	}{{box.ID, "", 401}, {foreign.ID, token.AccessToken, 403}} {
		a, _ := call(fast, "/api/v1/mail/mailboxes/"+tc.box+"/messages", tc.token)
		if a != tc.status {
			t.Fatalf("authorization: got %d want %d", a, tc.status)
		}
	}
}
