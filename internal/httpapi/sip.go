package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
)

func (s *Server) SetSIP(server *sipserver.Server) { s.sip = server }

func (s *Server) canAdminTenantSIP(admin *storage.User, tenantID string) bool {
	return s.isGlobalAdminUser(admin) || (admin.TenantID == tenantID && storage.HasRole(admin.Roles, storage.RoleTenantAdmin))
}

func (s *Server) handleTenantSIP(w http.ResponseWriter, r *http.Request, admin *storage.User, tenantID string) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.canAdminTenantSIP(admin, tenantID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "organization admin required"})
		return
	}
	s.handleSIPRouting(w, r, tenantID, "")
}

func (s *Server) adminSIPDomain(w http.ResponseWriter, r *http.Request, admin *storage.User, domainID string) *storage.Domain {
	w.Header().Set("Cache-Control", "no-store")
	if !s.adminCanManageDomain(r, admin, domainID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "domain admin required"})
		return nil
	}
	domain, err := s.store.GetDomainByID(r.Context(), domainID)
	if errors.Is(err, storage.ErrNotFound) {
		http.NotFound(w, r)
		return nil
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "domain lookup failed"})
		return nil
	}
	return domain
}

func (s *Server) handleDomainSIP(w http.ResponseWriter, r *http.Request, admin *storage.User, domainID string, provisioning bool) {
	domain := s.adminSIPDomain(w, r, admin, domainID)
	if domain == nil {
		return
	}
	if provisioning {
		s.handleDomainProvisioning(w, r, domain)
		return
	}
	s.handleSIPRouting(w, r, domain.TenantID, domain.ID)
}

func (s *Server) handleSIPRouting(w http.ResponseWriter, r *http.Request, tenantID, domainID string) {
	if s.sip == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "SIP is disabled"})
		return
	}
	var result sipserver.RoutingPlan
	var err error
	switch r.Method {
	case http.MethodGet:
		result, err = s.sip.GetDomainRouting(r.Context(), tenantID, domainID)
	case http.MethodPut:
		var plan sipserver.RoutingPlan
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&plan); err != nil || plan.Revision < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid SIP settings"})
			return
		}
		result, err = s.sip.PutDomainRouting(r.Context(), tenantID, domainID, plan)
	default:
		w.Header().Set("Allow", "GET, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s.writeSIPSettingsResult(w, result, err)
}

func (s *Server) writeSIPSettingsResult(w http.ResponseWriter, result any, err error) {
	if err == nil {
		writeJSON(w, http.StatusOK, result)
		return
	}
	code, message := http.StatusInternalServerError, "cannot save SIP settings"
	switch {
	case errors.Is(err, storage.ErrNotFound):
		code, message = http.StatusNotFound, "SIP settings scope not found"
	case errors.Is(err, storage.ErrSIPRoutingConflict):
		code, message = http.StatusConflict, err.Error()
	case errors.Is(err, sipserver.ErrSIPRoutingInvalid):
		code, message = http.StatusBadRequest, err.Error()
	default:
		s.log.Warn("SIP routing administration failed", "error", err)
	}
	writeJSON(w, code, map[string]string{"error": message})
}

func (s *Server) sipUser(w http.ResponseWriter, r *http.Request) *storage.User {
	au, err := s.userFromBearer(r)
	if err != nil {
		writeAuthError(w, err)
		return nil
	}
	user, err := s.store.GetUserByID(r.Context(), au.ID)
	if err != nil || !user.Enabled {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "user unavailable"})
		return nil
	}
	if !storage.ServiceAllowed(r.Context(), s.store, user, "sip") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "SIP is disabled by the service class"})
		return nil
	}
	return user
}

func (s *Server) handleSIPDirectory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	user := s.sipUser(w, r)
	if user == nil {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	entries, err := s.store.ListSIPExtensions(r.Context(), user.TenantID)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "cannot load phone directory"})
		return
	}
	writeJSON(w, 200, map[string]any{"entries": entries})
}

func (s *Server) handleSIPVoicemail(w http.ResponseWriter, r *http.Request) {
	user := s.sipUser(w, r)
	if user == nil {
		return
	}
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/sip/voicemail"), "/")
	s.serveSIPMedia(w, r, user.TenantID, user.ID, "voicemail", id)
}

func (s *Server) handleSIPQueues(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		w.Header().Set("Allow", "GET, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	user := s.sipUser(w, r)
	if user == nil {
		return
	}
	if r.Method == http.MethodGet {
		queues := []sipserver.QueueParticipation{}
		if s.sip != nil {
			var err error
			queues, err = s.sip.QueueParticipation(r.Context(), user)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot load queues"})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"queues": queues})
		return
	}
	var body struct {
		Extension string `json:"extension"`
		Joined    *bool  `json:"joined"`
		Paused    *bool  `json:"paused"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil || body.Extension == "" ||
		(body.Joined == nil) == (body.Paused == nil) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "queue extension and exactly one of joined or paused required"})
		return
	}
	if s.sip == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "queue not found"})
		return
	}
	var action sipserver.QueueAction
	switch {
	case body.Joined != nil && *body.Joined:
		action = sipserver.QueueJoin
	case body.Joined != nil:
		action = sipserver.QueueLeave
	case *body.Paused:
		action = sipserver.QueuePause
	default:
		action = sipserver.QueueResume
	}
	result, err := s.sip.ChangeQueueParticipation(r.Context(), user, body.Extension, action)
	if errors.Is(err, storage.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "queue not found"})
		return
	}
	if errors.Is(err, sipserver.ErrQueueNotJoined) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot change queue participation"})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) canViewSIPQueueOverview(ctx context.Context, user *storage.User, tenantID string) bool {
	if s.isGlobalAdminUser(user) {
		return true
	}
	if user.TenantID != tenantID {
		return false
	}
	if storage.HasRole(user.Roles, storage.RoleTenantAdmin) || storage.HasRole(user.Roles, storage.RoleSIPSupervisor) {
		return true
	}
	if !storage.HasRole(user.Roles, storage.RoleDomainAdmin) {
		return false
	}
	// Queue data includes callers and operators across the organization.
	domains, err := s.store.ListDomainsByTenant(ctx, tenantID)
	if err != nil || len(domains) == 0 {
		return false
	}
	managed, err := s.store.ListDomainAdminDomains(ctx, user.ID)
	if err != nil {
		return false
	}
	set := make(map[string]bool, len(managed))
	for _, id := range managed {
		set[id] = true
	}
	for _, domain := range domains {
		if !set[domain.ID] {
			return false
		}
	}
	return true
}

func (s *Server) sipQueueReadScope(w http.ResponseWriter, r *http.Request) (string, bool) {
	return s.sipQueueScope(w, r, http.MethodGet)
}

func (s *Server) sipQueueScope(w http.ResponseWriter, r *http.Request, method string) (string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != method {
		w.Header().Set("Allow", method)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return "", false
	}
	account, err := s.userFromBearer(r)
	if err != nil {
		writeAuthError(w, err)
		return "", false
	}
	user, err := s.store.GetUserByID(r.Context(), account.ID)
	if err != nil || !user.Enabled {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "user unavailable"})
		return "", false
	}
	tenantID := r.URL.Query().Get("tenant_id")
	if tenantID == "" {
		tenantID = user.TenantID
	}
	if !s.canViewSIPQueueOverview(r.Context(), user, tenantID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "SIP supervisor access required"})
		return "", false
	}
	if s.sip == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "SIP is disabled"})
		return "", false
	}
	return tenantID, true
}

func (s *Server) handleSIPQueueOverview(w http.ResponseWriter, r *http.Request) {
	tenantID, allowed := s.sipQueueReadScope(w, r)
	if !allowed {
		return
	}
	queues, err := s.sip.QueueOverview(r.Context(), tenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot load queue overview"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"queues": queues})
}

func (s *Server) handleSIPQueueCallbacks(w http.ResponseWriter, r *http.Request) {
	tenantID, allowed := s.sipQueueReadScope(w, r)
	if !allowed {
		return
	}
	callbacks, err := s.store.ListSIPQueueCallbacks(r.Context(), tenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot load SIP queue callbacks"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"callbacks": callbacks})
}

func (s *Server) handleSIPCallbackAction(w http.ResponseWriter, r *http.Request) {
	tenant, ok := s.sipQueueScope(w, r, http.MethodPost)
	if !ok {
		return
	}
	var body struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(&struct{}{}) != io.EOF || body.ID == "" || len(body.ID) > 128 || body.Action != "cancel" && body.Action != "now" && body.Action != "redial" {
		writeJSON(w, 400, map[string]string{"error": "expected callback ID and action"})
		return
	}
	err := s.sip.ControlCallback(r.Context(), tenant, body.ID, body.Action)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		writeJSON(w, 404, map[string]string{"error": "callback not found"})
	case errors.Is(err, sipserver.ErrCallbackChanged), errors.Is(err, storage.ErrSIPCallbackQueueFull):
		writeJSON(w, 409, map[string]string{"error": "callback changed or queue full"})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": "cannot update callback"})
	default:
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

func (s *Server) handleSIPQueueStats(w http.ResponseWriter, r *http.Request) {
	tenantID, allowed := s.sipQueueReadScope(w, r)
	if !allowed {
		return
	}
	query := r.URL.Query()
	from, fromErr := time.Parse(time.RFC3339, query.Get("from"))
	to, toErr := time.Parse(time.RFC3339, query.Get("to"))
	if fromErr != nil || toErr != nil || from.UnixMilli() >= to.UnixMilli() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "a valid, increasing from and to period is required"})
		return
	}
	stats, err := s.sip.QueueStats(r.Context(), tenantID, from, to)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot load queue statistics"})
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) serveSIPMedia(w http.ResponseWriter, r *http.Request, tenantID, userID, kind, id string) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if id == "" {
		items, err := s.store.ListSIPMedia(r.Context(), tenantID, userID, kind)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "cannot load SIP audio"})
			return
		}
		writeJSON(w, 200, map[string]any{"items": items})
		return
	}
	audio, err := s.store.OpenSIPMedia(r.Context(), tenantID, userID, kind, id)
	if errors.Is(err, storage.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "cannot load SIP audio"})
		return
	}
	w.Header().Set("Content-Type", "audio/wav")
	w.Header().Set("Content-Disposition", `inline; filename="tayga-call.wav"`)
	http.ServeContent(w, r, "tayga-call.wav", time.Time{}, audio)
}

func (s *Server) handleSIPWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	au, err := s.userFromBearer(r)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	if s.sip == nil {
		writeJSON(w, http.StatusOK, sipserver.WebState{})
		return
	}
	user, err := s.store.GetUserByID(r.Context(), au.ID)
	if err != nil || !user.Enabled {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "user unavailable"})
		return
	}
	req := sipserver.WebRequest{Action: "status", Session: r.Header.Get("X-Tayga-SIP-Session")}
	if r.Method == http.MethodPost {
		req = sipserver.WebRequest{}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 80<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid web phone request"})
			return
		}
	}
	video := req.Action == "video"
	if video {
		if req.Session == "" || req.CallID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "an active web phone call is required"})
			return
		}
		req.Action = "status"
	}
	state, err := s.sip.WebPhone(r.Context(), user, req)
	if err == nil {
		if video {
			s.startSIPVideoMeeting(w, r, user, state, req.CallID)
		} else {
			writeJSON(w, http.StatusOK, state)
		}
		return
	}
	code, message := http.StatusInternalServerError, "web phone operation failed"
	switch {
	case errors.Is(err, sipserver.ErrWebUnavailable):
		code, message = http.StatusNotFound, err.Error()
	case errors.Is(err, sipserver.ErrWebConflict):
		code, message = http.StatusConflict, err.Error()
	case errors.Is(err, sipserver.ErrWebRequest):
		code, message = http.StatusBadRequest, err.Error()
	}
	writeJSON(w, code, map[string]string{"error": message})
}

func (s *Server) handleAdminSIPExtension(w http.ResponseWriter, r *http.Request, admin *storage.User, id string) {
	user := s.adminTenantUser(w, r, admin, id)
	if user == nil {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	var err error
	switch r.Method {
	case http.MethodGet:
		var extension *storage.SIPExtension
		extension, err = s.store.GetSIPExtension(ctx, user.ID)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]string{"extension": extension.Number, "auth_username": user.Email})
			return
		}
	case http.MethodPut:
		var req struct {
			Extension string `json:"extension"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || user.AuthSource == "resource" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid SIP extension or user"})
			return
		}
		var password string
		password, err = sipserver.Provision(ctx, s.store, user, req.Extension)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]string{"extension": req.Extension, "auth_username": user.Email, "password": password})
			return
		}
	case http.MethodDelete:
		err = s.store.DeleteSIPExtension(ctx, user.ID)
		if err == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	default:
		w.Header().Set("Allow", "GET, PUT, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	code, message := http.StatusInternalServerError, "cannot manage SIP extension"
	switch {
	case errors.Is(err, sipserver.ErrExtension):
		code, message = http.StatusBadRequest, err.Error()
	case errors.Is(err, storage.ErrNotFound):
		code, message = http.StatusNotFound, "SIP extension not found"
	case errors.Is(err, storage.ErrAlreadyExists):
		code, message = http.StatusConflict, "extension already assigned in this organization"
	}
	writeJSON(w, code, map[string]string{"error": message})
}

func (s *Server) handleSIPCalls(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	user := s.sipUser(w, r)
	if user == nil {
		return
	}
	calls, err := s.store.ListSIPCalls(r.Context(), user.TenantID, user.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot load SIP calls"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"calls": calls})
}
