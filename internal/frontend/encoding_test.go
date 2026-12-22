package frontend

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
)

func TestEncodingPreference(t *testing.T) {
	for h, want := range map[string]string{
		"": "identity", "gzip, deflate, br": "br", "gzip;q=1, br;q=0.1": "gzip",
		"Br;Q=0, *;q=0.3": "gzip", "gzip;q=0, br;q=0": "identity",
		"*": "br", "br;q=NaN": "identity", "br; q=0.4, identity;q=1": "identity",
		"identity;q=0, zstd": "", "*;q=0": "", "identity;q=1,*;q=0": "identity",
	} {
		if got := selectEncoding(h); got != want {
			t.Errorf("%q => %q, want %q", h, got, want)
		}
	}
}

func TestEmbeddedEncodings(t *testing.T) {
	handler := Handler()
	get := func(method, url, enc string, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, url, nil)
		r.Header.Set("Accept-Encoding", enc)
		if len(headers) == 2 {
			r.Header.Set(headers[0], headers[1])
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, url := range []string{"/", "/mobile/", "/assets/app.js?v=1", "/assets/app.css", "/assets/favicon.svg", "/mobile/workspace.js", "/manifest.webmanifest"} {
		raw := get("GET", url, "identity")
		if raw.Code != 200 || !strings.Contains(raw.Header().Get("Vary"), "Accept-Encoding") {
			t.Fatal(url, raw.Code, raw.Header())
		}
		for _, enc := range []string{"br", "gzip"} {
			res := get("GET", url, enc)
			head := get("HEAD", url, enc)
			if res.Code != 200 || res.Header().Get("Content-Encoding") != enc || res.Header().Get("Content-Type") != raw.Header().Get("Content-Type") || head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(res.Body.Len()) || head.Header().Get("Cache-Control") != raw.Header().Get("Cache-Control") {
				t.Fatal(url, enc, res.Header(), head.Header())
			}
			t.Logf("%s %s %d -> %d", url, enc, raw.Body.Len(), res.Body.Len())
			partial := get("GET", url, enc, "Range", "bytes=0-9")
			if partial.Code != 206 || !bytes.Equal(partial.Body.Bytes(), res.Body.Bytes()[:10]) {
				t.Fatal("range", url)
			}
			var reader io.Reader = brotli.NewReader(res.Body)
			if enc == "gzip" {
				gz, err := gzip.NewReader(res.Body)
				if err != nil {
					t.Fatal(err)
				}
				defer gz.Close()
				reader = gz
			}
			data, err := io.ReadAll(reader)
			if err != nil || !bytes.Equal(data, raw.Body.Bytes()) {
				t.Fatal(url, enc, err)
			}
			if get("GET", url, enc, "If-None-Match", res.Header().Get("ETag")).Code != http.StatusNotModified {
				t.Fatal("etag", url)
			}
		}
	}
	for _, url := range []string{"/assets/city.jpg", "/assets/missing.js", "/mobile", "/api/v1/me"} {
		if get("GET", url, "br").Header().Get("Content-Encoding") != "" {
			t.Fatal(url)
		}
	}
	if get("GET", "/assets/app.js", "*;q=0").Code != 406 {
		t.Fatal("expected 406")
	}
}
