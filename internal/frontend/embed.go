// Package frontend embeds the built Web UI (placeholder until UI is implemented).
package frontend

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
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
	return http.FileServer(http.FS(sub))
}

// IsAssetPath permits only bundled files (and the application root), never
// directory listings or arbitrary API/DAV/private paths.
func IsAssetPath(path string) bool {
	if path == "/" {
		return true
	}
	name := strings.TrimPrefix(path, "/")
	if !fs.ValidPath(name) {
		return false
	}
	info, err := fs.Stat(Dist, "dist/"+name)
	return err == nil && !info.IsDir()
}
