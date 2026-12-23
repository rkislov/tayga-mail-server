// Package frontend embeds the built Web UI (placeholder until UI is implemented).
package frontend

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"strings"
	"time"
)

// Dist holds static assets under frontend/dist (including nested assets/).
//
//go:embed all:dist
var Dist embed.FS

// Handler serves embedded static files at /.
func Handler() http.Handler {
	sub, err := fs.Sub(Dist, "dist")
	if err != nil {
		return http.NotFoundHandler()
	}
	static := http.FileServer(http.FS(sub))
	index, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		return static
	}
	mobileAsset := func(name string) string {
		path := "mobile/" + name
		content, err := fs.ReadFile(sub, path)
		if err != nil {
			return "/" + path
		}
		hash := sha256.Sum256(content)
		return "/" + path + "?v=" + hex.EncodeToString(hash[:8])
	}
	mobileIndex := []byte(strings.NewReplacer(
		`<html `, `<html data-tayga-workspace="mobile" `,
		`width=device-width, initial-scale=1`, `width=device-width, initial-scale=1, viewport-fit=cover`,
		`<title>Tayga Mail</title>`, `<title>Тайга Workspace</title>`,
		`href="/manifest.webmanifest"`, `href="/mobile/manifest.webmanifest"`,
		`content="#375d2c"`, `content="#f1f7f3"`,
		`</head>`, `  <link rel="apple-touch-icon" href="/mobile/icon-180.png">
  <link rel="stylesheet" href="`+mobileAsset("workspace.css")+`">
</head>`,
		`</body>`, `  <script src="`+mobileAsset("workspace.js")+`"></script>
  <script src="`+mobileAsset("offline.js")+`"></script>
</body>`,
	).Replace(string(index)))
	assets := encodedAssets(sub, index, mobileIndex)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mobile":
			target := "/mobile/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusPermanentRedirect)
			return
		case "/mobile/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
		case "/mobile/manifest.webmanifest", "/manifest.webmanifest":
			w.Header().Set("Content-Type", "application/manifest+json")
		case "/mobile/sw.js", "/mobile/launch.js", "/mobile/workspace.js", "/mobile/offline.js", "/mobile/workspace.css":
			w.Header().Set("Cache-Control", "no-cache")
		}
		if assets[r.URL.Path].serve(w, r) {
			return
		}
		if r.URL.Path == "/mobile/" {
			http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(mobileIndex))
			return
		}
		static.ServeHTTP(w, r)
	})
}

// IsAssetPath permits only bundled files (and the application root), never
// directory listings or arbitrary API/DAV/private paths.
func IsAssetPath(path string) bool {
	if path == "/" || path == "/mobile" || path == "/mobile/" {
		return true
	}
	name := strings.TrimPrefix(path, "/")
	if !fs.ValidPath(name) {
		return false
	}
	info, err := fs.Stat(Dist, "dist/"+name)
	return err == nil && !info.IsDir()
}
