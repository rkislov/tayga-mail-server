package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
)

func (s *Server) handleTenantSIPDiagnostics(w http.ResponseWriter, r *http.Request, admin *storage.User, tenantID, suffix string) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.canAdminTenantSIP(admin, tenantID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "organization admin required"})
		return
	}
	if s.sip == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "SIP is disabled"})
		return
	}
	var result any
	var err error
	if suffix == "" {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		query := strings.TrimSpace(r.URL.Query().Get("q"))
		if len(query) > 256 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "SIP search query too long"})
			return
		}
		result, err = s.sip.Diagnostics(r.Context(), tenantID, query)
	} else {
		name, action, found := strings.Cut(suffix, "/")
		if !found || name == "" || action != "check" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		result, err = s.sip.ProbeDomainTrunk(r.Context(), tenantID, r.URL.Query().Get("domain_id"), name)
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, result)
	case errors.Is(err, storage.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, sipserver.ErrTrunkProbeBusy):
		w.Header().Set("Retry-After", "10")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot load SIP diagnostics"})
	}
}
