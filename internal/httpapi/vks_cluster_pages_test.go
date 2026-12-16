// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClusterMeetingCatalogProfile(t *testing.T) {
	const origin = "https://meet.example.test:8443"
	const room = "tms-0123456789abcdef0123456789abcdef"
	const path = "/api/v1/me"
	const entry = origin + "/?app=vks"
	profile := func(ref string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, origin+path, nil)
		r.Header.Set("Referer", ref)
		return r
	}
	for _, ref := range []string{entry, entry + "&room=" + room, entry + "&room=" + room + "&join=1"} {
		if !IsClusterMeetingCatalog(profile(ref)) {
			t.Fatalf("missed signed-in meeting link: %s", ref)
		}
	}
	for _, ref := range []string{
		"", "/?app=vks", "http://meet.example.test:8443/?app=vks", "ftp://meet.example.test:8443/?app=vks",
		"https://meet.example.test/?app=vks", "https://another.test:8443/?app=vks", "https://user@meet.example.test:8443/?app=vks",
		origin + "/meeting?room=" + room, origin + "/?app=mail", entry + "#extra", entry + "&app=mail",
		entry + "&room=invalid", entry + "&join=1", entry + "&room=" + room + "&room=" + room, entry + "&other=%zz",
	} {
		if IsClusterMeetingCatalog(profile(ref)) {
			t.Fatalf("unexpected catalog profile for %q", ref)
		}
	}
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.Method = http.MethodPatch },
		func(r *http.Request) { r.URL.RawQuery = "other=1" },
		func(r *http.Request) { r.URL.RawPath = "/api/v1/%6de" },
		func(r *http.Request) { r.Header.Add("Referer", entry) },
		func(r *http.Request) { r.Header.Set("Upgrade", "websocket") },
	} {
		r := profile(entry)
		change(r)
		if IsClusterMeetingCatalog(r) {
			t.Fatal("only the unambiguous GET profile is eligible")
		}
	}

	// An HTTP frontend may reach a coordinator via mTLS. Only verified
	// clients on that hop are allowed to supply the original origin.
	forwarded := httptest.NewRequest("GET", "https://backend.test"+path, nil)
	forwarded.Header.Set("Referer", "http://meet.example.test/?app=vks")
	forwarded.Header.Set("X-Forwarded-Proto", "http")
	forwarded.Header.Set("X-Forwarded-Host", "meet.example.test")
	if IsClusterMeetingCatalog(forwarded) {
		t.Fatal("untrusted forwarded origin")
	}
	forwarded.TLS.VerifiedChains = [][]*x509.Certificate{{{}}}
	if !IsClusterMeetingCatalog(forwarded) {
		t.Fatal("lost the original origin over mTLS")
	}

	f := newFileFixture(t)
	for _, test := range []struct {
		token string
		want  int
	}{{"", http.StatusUnauthorized}, {f.tokens[0], http.StatusOK}} {
		r := profile(entry)
		if test.token != "" {
			r.Header.Set("Authorization", "Bearer "+test.token)
		}
		w := httptest.NewRecorder()
		f.s.meetingCatalog(w, r)
		if w.Code != test.want {
			t.Fatalf("catalog profile returned %d, want %d", w.Code, test.want)
		}
	}
}
