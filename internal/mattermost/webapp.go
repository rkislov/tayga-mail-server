package mattermost

import (
	"context"
	_ "embed"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

//go:embed office_web.js
var chatOfficeWebPlugin []byte

// The pinned Web App places the edition badge immediately after the Mattermost wordmark.
const webAppBrandingStyle = `<style>
#global-header button[aria-controls="product-switcher-menu"] > span[tabindex="-1"] > svg[viewBox="0 0 182 30"] + span:last-child {
    display: none;
}
</style>`

// WebApp mounts the unmodified official client assets alongside the API under a
// dedicated subpath. No Mattermost server process is used.
func WebApp(dir string, api http.Handler) http.Handler {
	if dir == "" {
		dir = "data/mattermost/client"
	}
	files := http.StripPrefix("/mattermost/static/", http.FileServer(http.Dir(dir)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/mattermost/api/v4/"):
			clone := r.Clone(context.WithValue(r.Context(), webAppRequestKey{}, true))
			clone.URL.Path = strings.TrimPrefix(r.URL.Path, "/mattermost")
			if clone.Header.Get("Authorization") == "" {
				if token := sessionToken(clone); token != "" {
					clone.Header.Set("Authorization", "Bearer "+token)
				}
			}
			api.ServeHTTP(w, clone)
		case r.URL.Path == "/mattermost/bootstrap.js":
			w.Header().Set("Content-Type", "application/javascript")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(`window.publicPath="/mattermost/static/";`))
		case strings.HasPrefix(r.URL.Path, "/mattermost/plugins/"):
			a, ok := api.(*API)
			if !ok {
				http.NotFound(w, r)
				return
			}
			clone := r.Clone(r.Context())
			clone.URL.Path = strings.TrimPrefix(r.URL.Path, "/mattermost")
			if token := sessionToken(r); token != "" {
				clone.Header.Set("Authorization", "Bearer "+token)
			}
			a.ServePluginHTTP(w, clone)
		case strings.HasPrefix(r.URL.Path, "/mattermost/static/plugins/"):
			a, ok := api.(*API)
			if !ok {
				http.NotFound(w, r)
				return
			}
			a.webAppPluginAsset(w, r)
		case strings.HasPrefix(r.URL.Path, "/mattermost/static/"):
			if strings.HasSuffix(r.URL.Path, "/") {
				http.NotFound(w, r)
				return
			}

			if strings.HasSuffix(r.URL.Path, ".css") {
				clean := path.Clean(r.URL.Path)
				if !strings.HasPrefix(clean, "/mattermost/static/") {
					http.NotFound(w, r)
					return
				}
				rel := strings.TrimPrefix(clean, "/mattermost/static/")
				data, err := os.ReadFile(filepath.Join(dir, rel))
				if err != nil {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/css")
				_, _ = w.Write([]byte(strings.ReplaceAll(string(data), "/static/", "/mattermost/static/")))
				return
			}
			files.ServeHTTP(w, r)
		default:
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				wrongMethod(w)
				return
			}
			data, err := os.ReadFile(filepath.Join(dir, "root.html"))
			if err != nil {
				http.Error(w, "Mattermost Web App is not installed. Run scripts/install-mattermost-webapp.py.", http.StatusServiceUnavailable)
				return
			}
			html := strings.ReplaceAll(string(data), `"/static/`, `"/mattermost/static/`)
			html = strings.Replace(html, `<script id="publicPathInWindowScript"></script>`, webAppBrandingStyle+`<script src="/mattermost/bootstrap.js"></script>`, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			if r.Method != http.MethodHead {
				_, _ = w.Write([]byte(html))
			}
		}
	})
}

// Both URL namespaces share one adapter and therefore one live event stream.
type webAppRequestKey struct{}

func isWebAppRequest(r *http.Request) bool {
	ok, _ := r.Context().Value(webAppRequestKey{}).(bool)
	return ok
}

func (s *API) clientSiteURL(r *http.Request) string {
	if isWebAppRequest(r) {
		return strings.TrimRight(s.siteURL, "/") + "/mattermost"
	}
	return s.siteURL
}

func (s *API) webAppPluginAsset(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/mattermost/static/plugins/"), "/")
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	bundle, contentType := desktopProductAsset(parts[0], parts[1])
	if parts[0] == "tms-chat-office" && parts[1] == "main.js" && s.attachmentOffice != nil && s.attachmentOffice.ChatOfficeEnabled() {
		bundle, contentType = chatOfficeWebPlugin, "application/javascript; charset=utf-8"
	}

	if bundle != nil {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			wrongMethod(w)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodHead {
			_, _ = w.Write(bundle)
		}
		return
	}

	u, err := s.authenticate(r.Context(), sessionToken(r))
	if err != nil {
		fail(w, 401, "api.session", "Invalid session")
		return
	}
	rt, err := s.pluginRuntimeForScope(r.Context(), userScope(u))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	rt.ServeProductAsset(w, r, parts[0], parts[1])
}
