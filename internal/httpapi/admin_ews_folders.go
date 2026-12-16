// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/tayga/tms/internal/storage"
)

func (s *Server) handleAdminEWSFolders(w http.ResponseWriter, r *http.Request, admin *storage.User, userID string, parts []string) {
	w.Header().Set("Cache-Control", "private, no-store")
	user := s.adminTenantUser(w, r, admin, userID)
	if user == nil {
		return
	}
	if !s.cfgLive().FlowSync.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "FlowSync disabled"})
		return
	}
	switch {
	case len(parts) == 0:
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		folders, err := s.store.ListEWSRecoveryFolders(r.Context(), user.ID)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "cannot list EWS folders"})
			return
		}
		writeJSON(w, 200, map[string]any{"folders": folders})
	case len(parts) == 2 && parts[0] != "" && parts[1] == "recover":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		var confirm struct {
			FolderID string `json:"folder_id"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&confirm) != nil || dec.Decode(new(any)) != io.EOF || confirm.FolderID != parts[0] {
			writeJSON(w, 400, map[string]string{"error": "folder confirmation required"})
			return
		}
		requested, err := s.store.ScheduleEWSFolderRecovery(r.Context(), user.ID, confirm.FolderID)
		switch {
		case errors.Is(err, storage.ErrNotFound):
			writeJSON(w, 404, map[string]string{"error": "folder not found"})
		case errors.Is(err, storage.ErrEWSRecoveryRecent):
			writeJSON(w, 409, map[string]string{"error": "EWS folder recovery recently requested"})
		case err != nil:
			writeJSON(w, 500, map[string]string{"error": "cannot schedule EWS folder recovery"})
		default:
			s.log.Info("EWS folder recovery scheduled", "actor_id", admin.ID, "user_id", user.ID, "folder_id", confirm.FolderID)
			writeJSON(w, 202, map[string]any{"status": "scheduled", "requested_at": requested})
		}
	default:
		writeJSON(w, 404, map[string]string{"error": "not found"})
	}
}
