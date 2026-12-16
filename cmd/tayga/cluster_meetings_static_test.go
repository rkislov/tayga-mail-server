// SPDX-License-Identifier: Apache-2.0
package main

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestClusterMeetingPages(t *testing.T) {
	const room = "tms-0123456789abcdef0123456789abcdef"
	h := clusterMeetingPages(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	get := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, nil)
		h.ServeHTTP(w, r)
		if r.URL.RequestURI() != path {
			t.Fatalf("changed original request %q to %q", path, r.URL.RequestURI())
		}
		return w
	}

	var html string
	for _, path := range []string{
		"/meeting", "/meeting?room=" + room, "/?app=vks",
		"/?app=vks&room=" + room, "/?room=" + room + "&app=vks&join=1",
	} {
		w := get("GET", path)
		header := w.Header()
		csp := header.Get("Content-Security-Policy")
		expectedReferrer := "same-origin"
		if strings.HasPrefix(path, "/meeting") {
			expectedReferrer = "no-referrer"
		}
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "meeting-guest-page") ||
			header.Get("Cache-Control") != "no-store" || header.Get("Referrer-Policy") != expectedReferrer ||
			header.Get("X-Robots-Tag") != "noindex" || header.Get("X-Frame-Options") != "DENY" ||
			!strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "base-uri 'none'") {
			t.Fatalf("GET %s returned %d %v", path, w.Code, header)
		}
		if strings.HasPrefix(path, "/meeting") && !strings.Contains(csp, "default-src 'self'") {
			t.Fatalf("guest page lacks a local default policy: %s", csp)
		}
		html = w.Body.String()
		if head := get("HEAD", path); head.Code != http.StatusOK || head.Body.Len() != 0 {
			t.Fatalf("HEAD %s returned %d, %d bytes", path, head.Code, head.Body.Len())
		}
	}
	// Check the actual embedded HTML, so a change to the entry point
	// can't silently leave meeting guests dependent on a workspace node.
	deps := regexp.MustCompile(`<(?:script|link) [^>]*(?:src|href)="(/[^"]+)"`).FindAllStringSubmatch(html, -1)
	if len(deps) == 0 {
		t.Fatal("no dependencies found")
	}
	for _, dep := range deps {
		w := get("GET", dep[1])
		if w.Code != http.StatusOK || w.Body.Len() == 0 || w.Header().Get("X-Content-Type-Options") != "nosniff" ||
			strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("dependency %s returned %d %v", dep[1], w.Code, w.Header())
		}
	}

	for _, path := range []string{
		"/", "/?app=mail", "/?app=vks&app=chat", "/?app=vks&join=1", "/?app=vks&room=" + room + "&join=2",
		"/?app=vks&room=" + room + "&extra=1", "/?app=vks&room=invalid", "/?app=vks&room=" + room + "&room=" + room,
		"/meeting?guest=secret", "/meeting?room=%zz", "/meeting?app=vks", "/meeting/", "/%6deeting",
		"/api/v1/vks/guest/" + room, "/api/v1/me", "/__cluster/", "/index.html", "/mobile/", "/mobile/sw.js",
		"/assets/", "/assets/../index.html", "/assets/%61pp.js", "/assets/app.js.map", "/sw.js",
	} {
		if w := get("GET", path); w.Code != http.StatusTeapot {
			t.Fatalf("GET %s bypassed routing: %d", path, w.Code)
		}
	}
	for _, path := range []string{"/meeting", "/?app=vks", "/assets/app.js"} {
		if w := get("POST", path); w.Code != http.StatusTeapot {
			t.Fatalf("POST %s bypassed routing: %d", path, w.Code)
		}
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Upgrade", "websocket")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusTeapot {
			t.Fatalf("upgrade %s bypassed routing: %d", path, w.Code)
		}
	}
}
