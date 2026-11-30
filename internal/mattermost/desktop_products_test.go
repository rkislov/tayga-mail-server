package mattermost

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/chat"
)

func TestDesktopProductWebAppAndSession(t *testing.T) {
	f := setup(t)
	web := WebApp(t.TempDir(), f.api)
	manifests := httptest.NewRecorder()
	web.ServeHTTP(manifests, httptest.NewRequest(http.MethodGet, "/mattermost/api/v4/plugins/webapp", nil))
	config := httptest.NewRecorder()
	web.ServeHTTP(config, httptest.NewRequest(http.MethodGet, "/mattermost/api/v4/config/client", nil))
	if config.Code != http.StatusOK || !strings.Contains(config.Body.String(), `"DisableAppBar":"false"`) {
		t.Fatalf("missing app bar config: %d %s", config.Code, config.Body.String())
	}
	for _, kind := range desktopProductKinds {
		id := desktopProductPrefix + kind
		if manifests.Code != http.StatusOK || !strings.Contains(manifests.Body.String(), id) {
			t.Fatalf("missing %s manifest: %d %s", id, manifests.Code, manifests.Body.String())
		}
		for _, asset := range []struct{ name, contentType string }{
			{"main.js", "application/javascript; charset=utf-8"},
			{"icon.png", "image/png"},
		} {
			path := "/mattermost/static/plugins/" + id + "/" + asset.name
			w := httptest.NewRecorder()
			web.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != http.StatusOK || w.Header().Get("Content-Type") != asset.contentType || w.Body.Len() == 0 {
				t.Fatalf("%s: %d %s", path, w.Code, w.Header().Get("Content-Type"))
			}
		}
	}
	if err := f.api.EnablePlugins(filepath.Join(t.TempDir(), "plugins"), nil); err != nil {
		t.Fatal(err)
	}
	defer f.api.Close()
	scope := userScope(f.users[0])
	if _, err := f.api.pluginRuntimeForScope(t.Context(), scope); err != nil {
		t.Fatal(err)
	}
	path := "https://example.com/mm/" + chat.ID(scope.Key()) + "/products/bootstrap"
	for _, tc := range []struct {
		name, token, csrf, origin string
		want                      int
	}{
		{"matching session", f.tokens[0], "expected", "", http.StatusOK},
		{"missing CSRF", f.tokens[0], "", "", http.StatusUnauthorized},
		{"invalid CSRF", f.tokens[0], "invalid", "", http.StatusUnauthorized},
		{"foreign origin", f.tokens[0], "expected", "https://other.example", http.StatusUnauthorized},
		{"foreign tenant", f.tokens[3], "expected", "", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.AddCookie(&http.Cookie{Name: desktopProductToken, Value: tc.token})
			req.AddCookie(&http.Cookie{Name: desktopProductCSRF, Value: "expected"})
			req.Header.Set("X-TMS-Desktop-CSRF", tc.csrf)
			req.Header.Set("Origin", tc.origin)
			w := httptest.NewRecorder()
			f.api.ServeScopedPluginHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
		})
	}
}
