package httpapi

import (
	"errors"
	"net/http"

	"github.com/tayga/tms/internal/outlookchat"
	"github.com/tayga/tms/internal/storage"
)

func (s *Server) outlookChatAssets(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfgLive()
	if !cfg.ChatAvailable() || !cfg.FlowSync.Enabled {
		http.NotFound(w, r)
		return
	}
	outlookchat.Serve(w, r, cfg.HTTP.PublicURL)
}

// The user opts in from their own profile. Neither a mailbox selector nor an
// Office manifest is accepted from the client.
func (s *Server) handleOutlookChat(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	who, err := s.userFromBearer(r)
	if err != nil {
		writeJSON(w, 401, map[string]string{"error": "unauthorized"})
		return
	}
	if r.URL.RawQuery != "" || r.ContentLength != 0 {
		writeJSON(w, 400, map[string]string{"error": "unexpected parameters"})
		return
	}
	ctx := r.Context()
	u, err := s.store.GetUserByID(ctx, who.ID)
	if err != nil || !u.Enabled || u.AuthSource == "resource" || u.AuthSource == "bot" || u.AuthSource == "federated" {
		writeJSON(w, 403, map[string]string{"error": "mailbox required"})
		return
	}
	var app *storage.OutlookApp
	if r.Method == http.MethodGet || r.Method == http.MethodDelete {
		app, err = s.store.GetOutlookApp(ctx, who.ID, outlookchat.ID)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			writeJSON(w, 500, map[string]string{"error": "read failed"})
			return
		}
		if app != nil && !outlookchat.Managed(app.Manifest) {
			if r.Method == http.MethodGet {
				writeJSON(w, 200, map[string]bool{"conflict": true, "installed": false, "available": false})
			} else {
				writeJSON(w, 409, map[string]string{"error": "unmanaged add-in"})
			}
			return
		}
	}
	if r.Method == http.MethodDelete {
		// Revocation must also work if the domain has since disabled chat.
		if app != nil {
			err = s.store.UninstallMatchingOutlookApp(ctx, who.ID, outlookchat.ID, app.Manifest)
			if err != nil && !errors.Is(err, storage.ErrNotFound) {
				writeJSON(w, 500, map[string]string{"error": "uninstall failed"})
				return
			}
		}
		writeJSON(w, 200, map[string]bool{"installed": false})
		return
	}
	cfg := s.cfgLive()
	manifest := outlookchat.MailboxManifest(ctx, s.store, u, cfg.HTTP.PublicURL, cfg.FlowSync.Enabled && cfg.ChatAvailable())
	allowed := len(manifest) > 0
	switch r.Method {
	case http.MethodGet:
		state := map[string]bool{"available": allowed, "installed": app != nil}
		if app != nil {
			state["enabled"] = app.Enabled
			state["stale"] = len(manifest) != 0 && !outlookchat.MatchesInstallation(app.Manifest, manifest)
		}
		writeJSON(w, 200, state)
	case http.MethodPost:
		if !allowed {
			writeJSON(w, 403, map[string]string{"error": "chat unavailable"})
			return
		}
		err = s.store.InstallOutlookApp(ctx, u.ID, outlookchat.ID, manifest)
		if errors.Is(err, storage.ErrOutlookAppExists) || errors.Is(err, storage.ErrOutlookAppLimit) {
			writeJSON(w, 409, map[string]string{"error": "already installed or add-in limit reached"})
			return
		}
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "install failed"})
			return
		}
		writeJSON(w, 201, map[string]bool{"installed": true, "enabled": true})
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
