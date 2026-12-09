package mattermost

import (
	"bytes"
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

// Keep the pinned application's product switcher and channel layout intact.
const webAppBrandingStyle = `<style>
.tms-passkey-link { display: inline-block; margin-top: 12px; font-weight: 600; }
#global-header button[aria-controls="product-switcher-menu"] > span[tabindex="-1"] > svg[viewBox="0 0 182 30"] + span:last-child,
#global-header button[aria-controls="product-switcher-menu"]:has(> .tms-channels-brand) > span[tabindex="-1"]:has(> svg[viewBox="0 0 182 30"]) {
    display: none;
}
.tms-channels-brand {
    display: flex;
    align-items: center;
    gap: 7px;
    margin-left: 9px;
    font-size: 16px;
    font-weight: 600;
    color: rgba(var(--sidebar-text-rgb), .75);
}
.tms-channels-brand .icon { font-size: 21px; }
.tms-channel-header-actions {
    position: relative;
    display: flex;
    align-items: center;
    flex-shrink: 0;
    gap: 4px;
    order: 1;
}
#channel-header > .flex-parent > :is(#channel-info-btn, :has(#channel-info-btn)) { order: 2; }
#channel-header .tms-channel-call {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    margin-right: 4px;
    color: var(--button-bg);
    background-color: rgba(var(--button-bg-rgb), .08);
    font-weight: 600;
}
#channel-header .tms-channel-call:hover {
    color: var(--button-bg);
    background-color: rgba(var(--button-bg-rgb), .16);
}
#channel-header .tms-channel-popout {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    color: rgba(var(--center-channel-color-rgb), .64);
}
#channel-header .tms-channel-popout:hover {
    color: var(--center-channel-color);
    background: rgba(var(--center-channel-color-rgb), .08);
}
.tms-call-status,
.tms-insight-menu {
    position: absolute;
    z-index: 20;
    min-width: 220px;
    border: 1px solid rgba(var(--center-channel-color-rgb), .16);
    border-radius: 4px;
    color: var(--center-channel-color);
    background: var(--center-channel-bg);
    box-shadow: var(--elevation-3, 0 6px 20px rgba(0, 0, 0, .14));
}
.tms-call-status {
    top: 100%;
    right: 0;
    padding: 8px 12px;
}
.tms-call-status a { display: block; }
.tms-insight-control { position: relative; display: inline-flex; }
.tms-insight-control .tms-insight-trigger { display: inline-flex; align-items: center; gap: 4px; }
.NotificationSeparator:has(.tms-insight-separator) {
    display: grid;
    min-height: 32px;
    height: auto;
    margin: 0;
    place-items: center;
}
.NotificationSeparator:has(.tms-insight-separator) .separator__hr {
    position: absolute;
    top: 50%;
    width: 100%;
}
.NotificationSeparator:has(.tms-insight-separator) .separator__text { align-items: center; }
.tms-insight-separator { margin-left: 4px; pointer-events: auto; }
.tms-insight-separator .tms-insight-trigger {
    color: inherit;
    background: rgba(var(--mentions-highlight-bg-rgb), .08);
}
.tms-insight-composer { order: -1; }
.tms-insight-composer .tms-insight-trigger,
.tms-insight-header .tms-insight-trigger {
    justify-content: center;
    width: 32px;
    height: 32px;
    padding: 0;
    border: 0;
    color: rgba(var(--center-channel-color-rgb), .64);
    background-color: transparent;
    font-size: 16px;
}
.tms-insight-control .tms-insight-trigger:hover,
.tms-insight-control .tms-insight-trigger:focus-visible { background-color: rgba(var(--center-channel-color-rgb), .08); }
.tms-insight-menu {
    left: 0;
    top: calc(100% + 3px);
    width: max-content;
    max-width: 300px;
    text-align: left;
    white-space: normal;
    font-size: 14px;
}
.tms-insight-menu-floating {
    position: fixed;
    z-index: 100;
    max-height: min(270px, 60vh);
    overflow: auto;
}
.tms-insight-composer .tms-insight-menu { bottom: calc(100% + 3px); top: auto; }
.tms-insight-model {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    margin: 0;
    padding: 12px;
    border-bottom: 1px solid rgba(var(--center-channel-color-rgb), .12);
}
.tms-insight-model select { width: auto; max-width: 130px; }
.tms-insight-menu > button {
    display: flex;
    align-items: center;
    gap: 6px;
    width: 100%;
    padding: 9px 12px;
    color: inherit;
    background: transparent;
    border: 0;
    text-align: left;
}
.tms-insight-menu > button:hover,
.tms-insight-menu > button:focus-visible { background: rgba(var(--center-channel-color-rgb), .08); }
.tms-insight-menu > p {
    margin: 0;
    padding: 12px;
    border-top: 1px solid rgba(var(--center-channel-color-rgb), .12);
    color: rgba(var(--center-channel-color-rgb), .72);
    font-size: 12px;
}
.tms-insight-result { padding: 16px; }
.tms-insight-result h3 { margin: 0 0 8px; }
.tms-insight-agent { color: rgba(var(--center-channel-color-rgb), .72); }
.tms-insight-answer { white-space: pre-wrap; overflow-wrap: anywhere; }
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
		case r.URL.Path == "/mattermost/tayga-passkey" || r.URL.Path == "/mattermost/tayga-passkey.js":
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				wrongMethod(w)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			if r.URL.Path == "/mattermost/tayga-passkey.js" {
				w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
				_, _ = w.Write(passkeyLoginScript)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
			_, _ = w.Write(passkeyLoginPage)
		case r.URL.Path == "/mattermost/bootstrap.js":
			w.Header().Set("Content-Type", "application/javascript")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(`window.publicPath="/mattermost/static/";
(function () {
    function updatePasskeyLink() {
        const form = /^\/mattermost\/login(?:\/|$)/.test(window.location.pathname) && document.querySelector('#root form, #app-content form');
        if (!form || form.nextElementSibling?.classList.contains('tms-passkey-link')) return;
        const link = document.createElement('a');
        link.className = 'tms-passkey-link';
        link.href = '/mattermost/tayga-passkey';
        link.textContent = (navigator.language || '').startsWith('ru') ? 'Войти с ключом доступа Tayga' : 'Sign in with a Tayga passkey';
        form.after(link);
    }
    document.addEventListener('DOMContentLoaded', function () {
        updatePasskeyLink();
        new MutationObserver(updatePasskeyLink).observe(document.body, {subtree:true, childList:true});
    });
})();`))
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
		case path.Dir(r.URL.Path) == "/mattermost/static/i18n" && strings.HasPrefix(path.Base(r.URL.Path), "ru.") && strings.HasSuffix(r.URL.Path, ".json"):
			writeRussianWebAppTranslations(w, r, dir)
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

// The pinned Web App loads server translations after plugin translations on first load.
func writeRussianWebAppTranslations(w http.ResponseWriter, r *http.Request, dir string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		wrongMethod(w)
		return
	}
	filename := path.Base(r.URL.Path)
	data, err := os.ReadFile(filepath.Join(dir, "i18n", filename))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	data = bytes.Replace(data, []byte(`"sidebar_left.channel_navigator.jumpTo": "Найти канал"`),
		[]byte(`"sidebar_left.channel_navigator.jumpTo": "Найти каналы и людей"`), 1)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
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
