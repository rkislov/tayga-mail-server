package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tayga/tms/internal/storage"
)

func (s *Server) handleSIPWrapups(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user := s.sipUser(w, r)
	if user == nil {
		return
	}
	switch r.Method {
	case http.MethodGet:
		rows, err := s.store.ListSIPWrapups(r.Context(), user.TenantID, user.ID)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "cannot load call results"})
			return
		}
		writeJSON(w, 200, map[string]any{"calls": rows})
	case http.MethodPut:
		var req struct {
			CallID  string `json:"call_id"`
			Outcome string `json:"outcome"`
			Note    string `json:"note"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req) != nil || req.CallID == "" || utf8.RuneCountInString(req.Note) > 1000 {
			writeJSON(w, 400, map[string]string{"error": "invalid call result"})
			return
		}
		switch req.Outcome {
		case "resolved", "follow_up", "transferred", "other":
		default:
			writeJSON(w, 400, map[string]string{"error": "invalid call outcome"})
			return
		}
		err := s.store.CompleteSIPWrapup(r.Context(), user.TenantID, user.ID, req.CallID, req.Outcome, strings.TrimSpace(req.Note), time.Now().UnixMilli())
		if errors.Is(err, storage.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "cannot save call result"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "GET, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleSIPWrapupOverview(w http.ResponseWriter, r *http.Request) {
	tenant, ok := s.sipQueueReadScope(w, r)
	if !ok {
		return
	}
	rows, err := s.store.ListSIPWrapups(r.Context(), tenant, "")
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "cannot load call results"})
		return
	}
	writeJSON(w, 200, map[string]any{"calls": rows})
}
