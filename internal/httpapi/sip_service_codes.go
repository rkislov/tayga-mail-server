package httpapi

import (
	"net/http"

	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
)

func (s *Server) handleAdminSIPServiceCodes(w http.ResponseWriter, r *http.Request, admin *storage.User, tenantID string) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.canAdminTenantSIP(admin, tenantID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "organization admin required"})
		return
	}
	if s.sip == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "SIP is disabled"})
		return
	}

	var result sipserver.ServiceCodeSettings
	var err error
	switch r.Method {
	case http.MethodGet:
		result, err = s.sip.GetServiceCodes(r.Context(), tenantID)
	case http.MethodPut:
		var input struct {
			Revision int64                          `json:"revision"`
			Time     *sipserver.TimeServiceSettings `json:"time"`
		}
		if err := decodeMeetingRequest(w, r, &input, 1024); err != nil || input.Revision < 0 || input.Time == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid SIP service codes settings"})
			return
		}
		result, err = s.sip.PutServiceCodes(r.Context(), tenantID, input.Revision, *input.Time)
	default:
		w.Header().Set("Allow", "GET, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s.writeSIPSettingsResult(w, result, err)
}

func (s *Server) handleSIPServiceCodes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	user := s.sipUser(w, r)
	if user == nil {
		return
	}
	if s.sip == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "SIP is disabled"})
		return
	}
	codes := s.sip.UserServiceCodes(user.TenantID)
	participation, err := s.sip.QueueParticipation(r.Context(), user)
	if err != nil {
		s.log.Warn("cannot retrieve SIP queues for service codes", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot retrieve SIP service codes"})
		return
	}
	extensions := make([]string, 0, len(participation))
	for _, queue := range participation {
		extensions = append(extensions, queue.Extension)
	}
	writeJSON(w, http.StatusOK, map[string]any{"time": codes.Time, "queue": codes.Queue, "services": codes.Services, "queue_extensions": extensions})
}
