package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		" MAIL.example.test/ ":      "https://mail.example.test",
		"https://Example.TEST:8443": "https://example.test:8443",
		"http://127.0.0.1:8080/":    "http://127.0.0.1:8080",
		"http://[::1]":              "http://[::1]",
	} {
		if got, err := normalize(raw); err != nil || got != want {
			t.Errorf("normalize(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "http://mail.example.test", "http://localhost.example.test", "https://u@host", "https://host/path", "https://host?q", "https://host#frag", "host:65536", "host:0", "file:///tmp/test"} {
		if got, err := normalize(raw); err == nil {
			t.Errorf("unexpected origin %q from %q", got, raw)
		}
	}
}

// Use only the server's test CA, keeping the desktop client's redirect policy.
func testAPI(t *testing.T, h http.Handler) *client {
	t.Helper()
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	c := newClient(t.Context(), testVault(t), account{Origin: s.URL})
	c.http.Transport = s.Client().Transport
	return c
}

func checkAuthRequest(t *testing.T, r *http.Request, want map[string]string) {
	t.Helper()
	var got map[string]string
	if r.Header.Get("Authorization") != "" || r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&got) != nil || !maps.Equal(got, want) {
		t.Errorf("wrong authorization headers or fields for %s", r.URL.Path)
	}
}

func TestLoginRejectsRedirect(t *testing.T) {
	c := testAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/login" {
			t.Errorf("login followed redirect to %s", r.URL.Path)
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	}))
	if _, err := c.login("user@example.test", "test", "", ""); !errors.Is(err, statusError(307)) {
		t.Fatalf("redirect: %v", err)
	}
}

func TestLoginMFAAndOfflineCache(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		checkAuthRequest(t, r, map[string]string{"email": "user@example.test", "password": "one-time password"})
		io.WriteString(w, `{"mfa_required":true,"challenge":"nonce"}`)
	})
	mux.HandleFunc("POST /api/v1/auth/mfa/verify", func(w http.ResponseWriter, r *http.Request) {
		checkAuthRequest(t, r, map[string]string{"challenge": "nonce", "code": "012345"})
		io.WriteString(w, `{"access_token":"access","refresh_token":"refresh"}`)
	})
	mux.HandleFunc("GET /api/v1/me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access" {
			t.Error("missing access token")
		}
		io.WriteString(w, `{"id":"u","email":"user@example.test","display_name":"Тест","features":{"mattermost":true}}`)
	})
	const path = "/api/v1/mail/messages/1"
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"subject":"Встреча"}`)
	})
	c := testAPI(t, mux)
	challenge, err := c.login("user@example.test", "one-time password", "", "")
	if err != nil || challenge != "nonce" || c.Tokens.Access != "" {
		t.Fatalf("challenge: %q, %v", challenge, err)
	}
	var saved account
	if err := c.vault.load("session", &saved); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("session before MFA: %v", err)
	}
	if next, err := c.login("user@example.test", "one-time password", challenge, "012345"); err != nil || next != "" {
		t.Fatalf("MFA: %q, %v", next, err)
	}
	p, err := c.verify()
	if err != nil || p.ID != "u" || p.Name != "Тест" || !p.Features["mattermost"] {
		t.Fatalf("profile: %+v, %v", p, err)
	}
	if err := c.vault.load("session", &saved); err != nil || saved.ID != p.ID || saved.Tokens.Refresh != "refresh" {
		t.Fatalf("saved session: %v", err)
	}
	var msg struct{ Subject string }
	if err := c.get(path, &msg); err != nil {
		t.Fatal(err)
	}
	offline := newClient(t.Context(), c.vault, saved)
	if cached, err := offline.useOffline(); err != nil || cached.Name != p.Name {
		t.Fatalf("cached profile: %+v, %v", cached, err)
	}
	msg.Subject = ""
	if err := offline.get(path, &msg); err != nil || msg.Subject != "Встреча" {
		t.Fatalf("offline mail: %+v, %v", msg, err)
	}
	if err := offline.call("POST", path, nil, nil); !errors.Is(err, noCache) {
		t.Fatalf("offline mutation: %v", err)
	}
	if err := offline.get(path+"2", &msg); !errors.Is(err, noCache) {
		t.Fatalf("uncached message: %v", err)
	}
	offline.Verified = time.Now().Add(-9 * time.Hour)
	if err := offline.get(path, &msg); !errors.Is(err, noCache) {
		t.Fatalf("expired session: %v", err)
	}
	for _, change := range []func(*account){
		func(a *account) { a.ID = "other" },
		func(a *account) { a.Origin = "https://other.example.test" },
		func(a *account) { a.Verified = time.Now().Add(-9 * time.Hour) },
		func(a *account) { a.Verified = time.Now().Add(time.Hour) },
	} {
		a := saved
		change(&a)
		if _, err := newClient(t.Context(), c.vault, a).useOffline(); err == nil {
			t.Errorf("unexpected offline access for %s at %s (%v)", a.ID, a.Origin, a.Verified)
		}
	}
}

func TestConcurrentRefresh(t *testing.T) {
	const n = 4
	var stale, refresh atomic.Int32
	ready := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"tokens":{"access_token":"old","refresh_token":"renew"}}`)
	})
	mux.HandleFunc("POST /api/v1/auth/token", func(w http.ResponseWriter, r *http.Request) {
		checkAuthRequest(t, r, map[string]string{"grant_type": "refresh_token", "refresh_token": "renew"})
		refresh.Add(1)
		io.WriteString(w, `{"access_token":"new","refresh_token":"rotated"}`)
	})
	mux.HandleFunc("GET /api/v4/users/me", func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer old":
			// All calls must have sent the same expired token before any can retry.
			if stale.Add(1) == n {
				close(ready)
			}
			select {
			case <-ready:
			case <-time.After(5 * time.Second):
				t.Error("concurrent requests did not reach the server")
			}
			w.WriteHeader(http.StatusUnauthorized)
		case "Bearer new":
			io.WriteString(w, `{"id":"u"}`)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	})
	c := testAPI(t, mux)
	if _, err := c.login("user@example.test", "test", "", ""); err != nil {
		t.Fatal(err)
	}
	c.ID = "u"
	results := make(chan error, n)
	for range n {
		go func() {
			var out struct{ ID string }
			err := c.get(mm+"users/me", &out)
			if err == nil && out.ID != "u" {
				err = fmt.Errorf("wrong user %q", out.ID)
			}
			results <- err
		}()
	}
	for range n {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if got := refresh.Load(); got != 1 {
		t.Errorf("got %d token refreshes, want 1", got)
	}
	var a account
	if err := c.vault.load("session", &a); err != nil || a.Tokens.Access != "new" || a.Tokens.Refresh != "rotated" {
		t.Errorf("rotated tokens not persisted: %v", err)
	}
}

func TestInvalidProfileAndRevokedCache(t *testing.T) {
	c := testAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/me" {
			io.WriteString(w, `{"id":"other","email":"other@example.test"}`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	c.ID = "u"
	if _, err := c.verify(); err == nil || c.ID != "u" {
		t.Fatal("accepted a different account")
	}
	const path = "/api/v1/mail/messages/1"
	if err := c.vault.save(c.scope(path), "cached"); err != nil {
		t.Fatal(err)
	}
	var msg string
	if err := c.get(path, &msg); !errors.Is(err, statusError(403)) {
		t.Fatalf("revoked access: %v", err)
	}
	if _, err := c.vault.get(c.scope(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("revoked message still cached: %v", err)
	}
}
