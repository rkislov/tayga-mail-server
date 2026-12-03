package frontend

import "testing"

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
