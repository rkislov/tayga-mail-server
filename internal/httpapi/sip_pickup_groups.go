package httpapi

import (
	"net/http"

	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
)

func (s *Server) handleSIPPickupGroups(w http.ResponseWriter, r *http.Request, admin *storage.User, tenantID string) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.canAdminTenantSIP(admin, tenantID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "organization admin required"})
		return
	}
	if s.sip == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "SIP is disabled"})
		return
	}
	var view sipserver.PickupGroupsView
	var err error
	switch r.Method {
	case http.MethodGet:
		view, err = s.sip.GetPickupGroups(r.Context(), tenantID)
	case http.MethodPut:
		var input struct {
			Revision int64                   `json:"revision"`
			Groups   []sipserver.PickupGroup `json:"groups"`
		}
		if err := decodeMeetingRequest(w, r, &input, 4<<20); err != nil || input.Revision < 0 || input.Groups == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid SIP call pickup groups"})
			return
		}
		view, err = s.sip.PutPickupGroups(r.Context(), tenantID, input.Revision, input.Groups)
	default:
		w.Header().Set("Allow", "GET, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s.writeSIPSettingsResult(w, view, err)
}
