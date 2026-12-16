// SPDX-License-Identifier: Apache-2.0
package main

import (
	"net/http"

	embeddedUI "github.com/tayga/tms/internal/frontend"
	"github.com/tayga/tms/internal/httpapi"
)

// clusterMeetingPages serves only the meeting entry points and their bundled
// dependencies on a frontend without a workspace. Requests for data, including
// previews, must still go through normal authorization and routing.
func clusterMeetingPages(next http.Handler) http.Handler {
	web := embeddedUI.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
			r.URL.EscapedPath() != r.URL.Path || r.Header.Get("Upgrade") != "" {
			next.ServeHTTP(w, r)
			return
		}
		switch r.URL.Path {
		case "/", "/meeting":
			if !httpapi.IsClusterMeetingPage(r.URL) {
				next.ServeHTTP(w, r)
				return
			}
			// The signed-in app also supports externally hosted Jitsi.
			// The guest page uses only local resources and the SFU API.
			csp := "base-uri 'none'; frame-ancestors 'none'; object-src 'none'"
			referrer := "same-origin"
			if r.URL.Path == "/meeting" {
				referrer = "no-referrer"
				csp += "; default-src 'self'; frame-src 'none'; form-action 'none'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' blob:"
			}
			w.Header().Set("Content-Security-Policy", csp)
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", referrer)
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("X-Robots-Tag", "noindex")
			r = r.Clone(r.Context())
			r.URL.Path, r.URL.RawQuery = "/", ""
		case "/manifest.webmanifest", "/mobile/launch.js", "/mobile/icon-192.png", "/mobile/icon-512.png",
			"/assets/favicon.svg", "/assets/tayga-tree.svg", "/assets/tayga-forest.jpg", "/assets/tayga-forest@2x.jpg",
			"/assets/app.css", "/assets/ckeditor5/ckeditor5.css", "/assets/markdown-it.js", "/assets/app.js":
		default:
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		web.ServeHTTP(w, r)
	})
}
