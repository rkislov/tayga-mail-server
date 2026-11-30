package mattermost

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebAppRouting(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "root.html"), []byte(`<script id="publicPathInWindowScript"></script><script src="/static/main.js"></script>`), 0600)
	os.WriteFile(filepath.Join(dir, "main.js"), []byte(`/* upstream */`), 0600)
	os.WriteFile(filepath.Join(dir, "main.css"), []byte(`url(/static/font.woff)`), 0600)
	h := WebApp(dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v4/system/ping" {
			t.Error(r.URL.Path)
		}
		w.WriteHeader(204)
	}))
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"/mattermost/tms-team/channels/town-square", "/mattermost/bootstrap.js", 200},
		{"/mattermost/static/main.js", "/* upstream */", 200},
		{"/mattermost/static/main.css", "/mattermost/static/font.woff", 200},
		{"/mattermost/static/missing.js", "404", 404},
		{"/mattermost/api/v4/system/ping", "", 204},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.body) {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body.String())
		}
	}
}
func TestWebAppDiscoveryURL(t *testing.T) {
	f := setup(t)
	w := httptest.NewRecorder()
	WebApp(t.TempDir(), f.api).ServeHTTP(w, httptest.NewRequest("GET", "/mattermost/api/v4/config/client", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"SiteURL":"https://chat.example.com/mattermost"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	// The root API keeps its original URL for existing clients.
	config := f.call(t, "GET", "/config/client", "", nil, 200)
	if config["SiteURL"] != "https://chat.example.com" {
		t.Fatal(config)
	}
}

func TestWebLoginCookies(t *testing.T) {
	f := setup(t)
	login := func(origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "https://chat.example.com/api/v4/users/login", strings.NewReader(`{"login_id":"alice@example.com","password":"secret"}`))
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		f.api.ServeHTTP(w, r)
		return w
	}
	if w := login("https://foreign.example"); w.Code != 403 {
		t.Fatal(w.Code)
	}
	w := login("https://chat.example.com")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	cookies := map[string]*http.Cookie{}
	for _, cookie := range w.Result().Cookies() {
		cookies[cookie.Name] = cookie
		if cookie.Path != "/mattermost" || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
			t.Fatal(cookie)
		}
	}
	if len(cookies) != 3 || cookies["MMAUTHTOKEN"] == nil || !cookies["MMAUTHTOKEN"].HttpOnly || cookies["MMCSRF"] == nil || cookies["MMCSRF"].HttpOnly || cookies["MMUSERID"] == nil || cookies["MMUSERID"].HttpOnly {
		t.Fatal("invalid session cookies")
	}
	r := httptest.NewRequest("GET", "/mattermost/api/v4/users/me", nil)
	for _, cookie := range cookies {
		r.AddCookie(cookie)
	}
	got := httptest.NewRecorder()
	WebApp(t.TempDir(), f.api).ServeHTTP(got, r)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
}
