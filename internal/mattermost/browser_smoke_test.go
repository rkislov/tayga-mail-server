package mattermost

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func TestBrowserSmokeServer(t *testing.T) {
	if os.Getenv("TMS_MM_SMOKE") != "1" {
		t.Skip("manual real-webapp smoke server")
	}
	f, _, _ := agentsFixture(t)
	configureInsightAgent(t, f)
	api := New(f.store, f.api.auth, slog.New(slog.NewTextHandler(os.Stderr, nil)), "http://127.0.0.1:18087")
	api.SetChannelCallStarter(func(context.Context, *storage.User, string) (string, error) {
		return "https://meet.example.test/session", nil
	}, func(context.Context, *storage.User) (bool, error) { return true, nil })
	mux := http.NewServeMux()
	mux.Handle("/mattermost/", WebApp("../../data/mattermost/client", api))
	t.Log("alice@example.com / secret; listening on 18087")
	if err := http.ListenAndServe("127.0.0.1:18087", mux); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserSessionCSRF(t *testing.T) {
	f := setup(t)
	req := httptest.NewRequest("GET", "/api/v4/users/me", nil)
	req.AddCookie(&http.Cookie{Name: "MMAUTHTOKEN", Value: f.tokens[0]})
	w := httptest.NewRecorder()
	f.api.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	req = httptest.NewRequest("POST", "/api/v4/users/logout", nil)
	req.AddCookie(&http.Cookie{Name: "MMAUTHTOKEN", Value: f.tokens[0]})
	w = httptest.NewRecorder()
	f.api.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatal("cookie mutation without CSRF accepted", w.Code)
	}
	req.AddCookie(&http.Cookie{Name: "MMCSRF", Value: "test-csrf"})
	req.Header.Set("X-CSRF-Token", "test-csrf")
	w = httptest.NewRecorder()
	f.api.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	f.call(t, "GET", "/users/me", f.tokens[0], nil, 401)
}
