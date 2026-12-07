package httpapi

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tayga/tms/internal/storage"
)

type clientCertificateAdminView struct {
	Enabled          bool                        `json:"enabled"`
	IssuerReady      bool                        `json:"issuer_ready"`
	LegacyEnrollment bool                        `json:"legacy_enrollment"`
	AccountActive    bool                        `json:"account_active"`
	Certificates     []storage.ClientCertificate `json:"certificates"`
}

func (s *Server) handleAdminClientCertificates(w http.ResponseWriter, r *http.Request, admin *storage.User, id string, parts []string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	target := s.adminTenantUser(w, r, admin, id)
	if target == nil {
		return
	}
	// A scoped administrator may issue credentials for users in scope, never for peers or higher roles.
	if !s.isGlobalAdminUser(admin) && s.isAdminUser(target) && admin.ID != target.ID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cannot manage another administrator's client certificate"})
		return
	}
	if target.AuthSource != "" && target.AuthSource != "local" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "client certificates require a local account"})
		return
	}
	cfg := s.cfg.ClientCertificateAuth
	if !cfg.Enabled || r.TLS == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "certificate login is unavailable on this listener"})
		return
	}
	ctx := r.Context()
	if len(parts) == 1 && r.Method == http.MethodDelete {
		digest, err := hex.DecodeString(parts[0])
		if err != nil || len(digest) != 32 || parts[0] != strings.ToLower(parts[0]) {
			http.NotFound(w, r)
			return
		}
		err = s.store.RevokeClientCertificate(ctx, target.ID, parts[0])
		if errors.Is(err, storage.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			s.clientCertificateAdminError(w, err)
			return
		}
		s.log.Info("client certificate revoked", "admin_id", admin.ID, "user_id", target.ID, "fingerprint", parts[0])
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if len(parts) != 0 {
		http.NotFound(w, r)
		return
	}

	policy, err := s.store.ClientCertificatePolicy(ctx, target.ID)
	if err != nil {
		s.clientCertificateAdminError(w, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		certificates, err := s.store.ListClientCertificates(ctx, target.ID)
		if err != nil {
			s.clientCertificateAdminError(w, err)
			return
		}
		legacy := false
		for _, userID := range cfg.Bindings {
			legacy = legacy || userID == target.ID
		}
		writeJSON(w, http.StatusOK, clientCertificateAdminView{Enabled: policy.Enabled,
			IssuerReady:      s.clientCertificateIssuer != nil,
			LegacyEnrollment: legacy && (policy.Revision == 0 || policy.Enabled),
			AccountActive:    target.Enabled, Certificates: certificates})
	case http.MethodPatch:
		var input struct {
			Enabled *bool `json:"enabled"`
		}
		if !readClientCertificateRequest(w, r, &input) || input.Enabled == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid certificate authorization policy"})
			return
		}
		if *input.Enabled && !target.Enabled {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "account is disabled"})
			return
		}
		if err := s.store.SetClientCertificatePolicy(ctx, target.ID, *input.Enabled); err != nil {
			s.clientCertificateAdminError(w, err)
			return
		}
		s.log.Info("client certificate policy changed", "admin_id", admin.ID, "user_id", target.ID, "enabled", *input.Enabled)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPost:
		if !policy.Enabled || !target.Enabled {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "enable certificate login for this account first"})
			return
		}
		if s.clientCertificateIssuer == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "client certificate issuer is not configured"})
			return
		}
		var input struct {
			Label    string `json:"label"`
			Platform string `json:"platform"`
		}
		if !readClientCertificateRequest(w, r, &input) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid device details"})
			return
		}
		input.Label = strings.TrimSpace(input.Label)
		if (input.Platform != "ios" && input.Platform != "android") || input.Label == "" ||
			utf8.RuneCountInString(input.Label) > 80 || strings.ContainsFunc(input.Label, unicode.IsControl) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid device details"})
			return
		}
		bundle, err := s.clientCertificateIssuer.issue(target.Email, input.Label, input.Platform, time.Now())
		if err != nil {
			s.clientCertificateAdminError(w, err)
			return
		}
		err = s.store.InsertClientCertificate(ctx, target.ID, policy.Revision, bundle.Certificate)
		if errors.Is(err, storage.ErrNotFound) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "certificate authorization changed before issuance completed"})
			return
		}
		if err != nil {
			s.clientCertificateAdminError(w, err)
			return
		}
		s.log.Info("client certificate issued", "admin_id", admin.ID, "user_id", target.ID,
			"platform", input.Platform, "fingerprint", bundle.Certificate.Fingerprint)
		writeJSON(w, http.StatusCreated, bundle)
	default:
		w.Header().Set("Allow", "GET, PATCH, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func readClientCertificateRequest(w http.ResponseWriter, r *http.Request, value any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	decoder.DisallowUnknownFields()
	return decoder.Decode(value) == nil && decoder.Decode(new(any)) == io.EOF
}

func (s *Server) clientCertificateAdminError(w http.ResponseWriter, err error) {
	s.log.Error("client certificate management failed", "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "client certificate management failed"})
}
