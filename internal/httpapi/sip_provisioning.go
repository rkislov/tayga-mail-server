package httpapi

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
)

func (s *Server) handleDomainProvisioning(w http.ResponseWriter, r *http.Request, domain *storage.Domain) {
	w.Header().Set("Cache-Control", "no-store")
	if s.sip == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "SIP is disabled"})
		return
	}
	var plan sipserver.DomainProvisioningPlan
	var err error
	switch r.Method {
	case http.MethodGet:
		plan, err = s.sip.DomainProvisioning(r.Context(), domain.TenantID, domain.ID)
	case http.MethodPut:
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&plan); err != nil || plan.Revision < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid phone provisioning settings"})
			return
		}
		plan, err = s.sip.PutDomainProvisioning(r.Context(), domain.TenantID, domain.ID, plan)
	default:
		w.Header().Set("Allow", "GET, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, plan)
	case errors.Is(err, storage.ErrSIPRoutingConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, sipserver.ErrSIPRoutingInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, storage.ErrNotFound):
		http.NotFound(w, r)
	default:
		s.log.Warn("cannot manage SIP provisioning", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot manage phone provisioning"})
	}
}

func (s *Server) handleUserPhoneProvisioning(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	user := s.sipUser(w, r)
	if user == nil {
		return
	}
	const path = "/api/v1/sip/provisioning"
	mac := strings.Trim(strings.TrimPrefix(r.URL.Path, path), "/")
	if mac == "" {
		devices := []sipserver.PhoneAssignment{}
		if s.sip != nil {
			devices = s.sip.UserPhoneAssignments(user)
		}
		writeJSON(w, http.StatusOK, map[string]any{"devices": devices})
		return
	}
	if s.sip == nil || len(mac) != 12 {
		http.NotFound(w, r)
		return
	}
	if _, err := hex.DecodeString(mac); err != nil {
		http.NotFound(w, r)
		return
	}
	data, err := s.sip.UserPhonePackage(r.Context(), user, strings.ToLower(mac))
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			http.NotFound(w, r)
		} else {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot generate phone settings"})
		}
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="tayga-phone-`+strings.ToLower(mac)+`.zip"`)
	_, _ = w.Write(data)
}
