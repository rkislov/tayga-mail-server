package frontend

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestAssetPathDoesNotExposeAPIsOrDirectories(t *testing.T) {
	for _, path := range []string{"/", "/index.html"} {
		if !IsAssetPath(path) {
			t.Errorf("missing app asset: %s", path)
		}
	}
	for _, path := range []string{"/assets/", "/assets", "/../index.html", "//index.html", "/api/v1/auth/login", "/__cluster/tunnel/smtp", "/dav/cal/", "/unknown-file"} {
		if IsAssetPath(path) {
			t.Errorf("non-asset served locally: %s", path)
		}
	}
}

func TestWorkspacePagesRemainInMainColumn(t *testing.T) {
	page := httptest.NewRecorder()
	Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	doc, err := html.Parse(strings.NewReader(page.Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	pages := 0
	for node := range doc.Descendants() {
		if !hasClass(node, "app-page") {
			continue
		}
		pages++
		if !hasClass(node.Parent, "app-main") {
			t.Errorf("page %v is outside the main column", node.Attr)
		}
	}
	if pages == 0 {
		t.Fatal("no workspace pages found")
	}
}

func hasClass(node *html.Node, class string) bool {
	if node == nil {
		return false
	}
	for _, attribute := range node.Attr {
		if attribute.Key == "class" {
			for _, name := range strings.Fields(attribute.Val) {
				if name == class {
					return true
				}
			}
		}
	}
	return false
}

func TestMobileWorkspaceHasItsOwnShell(t *testing.T) {
	handler := Handler()
	request := httptest.NewRecorder()
	handler.ServeHTTP(request, httptest.NewRequest(http.MethodGet, "/mobile?source=home", nil))
	if request.Code != http.StatusPermanentRedirect || request.Header().Get("Location") != "/mobile/?source=home" {
		t.Fatalf("mobile redirect: %d %q", request.Code, request.Header().Get("Location"))
	}
	request = httptest.NewRecorder()
	handler.ServeHTTP(request, httptest.NewRequest(http.MethodGet, "/mobile/", nil))
	if request.Code != http.StatusOK || request.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("mobile response: %d %v", request.Code, request.Header())
	}
	for _, content := range []string{`data-tayga-workspace="mobile"`, "viewport-fit=cover", "/mobile/manifest.webmanifest", "/mobile/workspace.js", "/mobile/offline.js"} {
		if !strings.Contains(request.Body.String(), content) {
			t.Errorf("mobile page missing %q", content)
		}
	}
	worker := httptest.NewRecorder()
	handler.ServeHTTP(worker, httptest.NewRequest(http.MethodGet, "/mobile/sw.js", nil))
	for _, path := range []string{"/mobile/workspace.css", "/mobile/workspace.js", "/mobile/offline.js"} {
		pattern := regexp.MustCompile(regexp.QuoteMeta(path) + `\?v=[0-9a-f]{16}`)
		versioned := pattern.FindString(request.Body.String())
		if versioned == "" || !strings.Contains(worker.Body.String(), `"`+versioned+`"`) {
			t.Errorf("mobile asset %s must have the same version in the page and the offline cache", path)
		}
	}
	for _, path := range []string{"/mobile/", "/mobile/icon-192.png", "/mobile/icon-512.png", "/mobile/sw.js"} {
		if !IsAssetPath(path) {
			t.Errorf("missing mobile asset %s", path)
		}
	}
	request = httptest.NewRecorder()
	handler.ServeHTTP(request, httptest.NewRequest(http.MethodGet, "/mobile/manifest.webmanifest", nil))
	if request.Code != http.StatusOK || request.Header().Get("Content-Type") != "application/manifest+json" {
		t.Fatalf("invalid manifest response: %d %v", request.Code, request.Header())
	}
}

func TestInstalledWorkspaceLaunchRetainsLegacyIdentity(t *testing.T) {
	handler := Handler()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("manifest response %d", response.Code)
	}
	manifest := response.Body.String()
	for _, field := range []string{`"id":"/"`, `"scope":"/"`, `"start_url":"/mobile/"`, `"src":"/mobile/icon-192.png"`, `"src":"/mobile/icon-512.png"`} {
		if !strings.Contains(manifest, field) {
			t.Errorf("legacy PWA manifest missing %q", field)
		}
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `src="/mobile/launch.js"`) || !IsAssetPath("/mobile/launch.js") {
		t.Fatalf("desktop launcher missing or unavailable")
	}
}
