package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

type adminQuotaRequest struct {
	QuotaBytes int64 `json:"quota_bytes"`
}

type adminCreateUserRequest struct {
	Email       string `json:"email"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
	QuotaBytes  int64  `json:"quota_bytes"`
}

// adminTenantUser loads a user in the admin's tenant/domain scope or writes an error response.
func (s *Server) adminTenantUser(w http.ResponseWriter, r *http.Request, admin *storage.User, id string) *storage.User {
	target, err := s.store.GetUserByID(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return nil
	}
	if !s.adminCanManageUser(r, admin, target) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return nil
	}
	return target
}

func (s *Server) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	admin, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/users")
	path = strings.Trim(path, "/")
	if id, suffix, found := strings.Cut(path, "/"); found && id != "" && suffix == "sip" {
		s.handleAdminSIPExtension(w, r, admin, id)
		return
	}

	parts := strings.Split(path, "/")
	if len(parts) >= 3 && parts[0] != "" && parts[1] == "flowsync" && parts[2] == "folders" {
		s.handleAdminEWSFolders(w, r, admin, parts[0], parts[3:])
		return
	}
	if len(parts) == 2 && parts[0] != "" && parts[1] == "flowsync" {
		w.Header().Set("Cache-Control", "private, no-store")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			writeJSON(w, 405, map[string]string{"error": "method not allowed"})
			return
		}
		user := s.adminTenantUser(w, r, admin, parts[0])
		if user == nil {
			return
		}
		snapshot, err := s.flowDiagnostics.Snapshot(r.Context(), s.store, user.ID)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "cannot load FlowSync diagnostics"})
			return
		}
		writeJSON(w, 200, snapshot)
		return
	}
	if len(parts) >= 2 && parts[0] != "" && parts[1] == "client-certificates" {
		s.handleAdminClientCertificates(w, r, admin, parts[0], parts[2:])
		return
	}
	if len(parts) >= 2 && parts[1] == "aliases" {
		s.handleMailboxAliases(w, r, admin, parts)
		return
	}

	switch {
	case r.Method == http.MethodDelete && path != "" && !strings.Contains(path, "/"):
		target := s.adminTenantUser(w, r, admin, path)
		if target == nil {
			return
		}
		if target.ID == admin.ID || s.isGlobalAdminUser(target) {
			writeJSON(w, 409, map[string]string{"error": "cannot delete yourself or a global administrator"})
			return
		}
		if err := s.store.DeleteUser(r.Context(), target.ID); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "deleted"})
	case r.Method == http.MethodGet && path == "":
		domainID := strings.TrimSpace(r.URL.Query().Get("domain_id"))
		tenantID := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
		var (
			users []*storage.User
			err   error
		)
		switch {
		case domainID != "":
			dom, derr := s.store.GetDomainByID(r.Context(), domainID)
			if derr != nil {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "domain not found"})
				return
			}
			if !s.adminCanAccessTenant(r, admin, dom.TenantID) || !s.adminCanManageDomain(r, admin, dom.ID) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
				return
			}
			users, err = s.store.ListUsersByDomain(r.Context(), domainID)
		case tenantID != "":
			if !s.adminCanAccessTenant(r, admin, tenantID) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
				return
			}
			users, err = s.store.ListUsersByTenant(r.Context(), tenantID)
		default:
			users, err = s.store.ListUsersByTenant(r.Context(), admin.TenantID)
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		search := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
		visible := users[:0]
		for _, user := range users {
			if user.AuthSource != "resource" && s.adminCanManageUser(r, admin, user) &&
				adminAccountMatches(user.DisplayName, user.Email, search) {
				visible = append(visible, user)
			}
		}
		query := r.URL.Query()
		if query.Has("page") || query.Has("page_size") {
			s.writeAdminAccountsPage(w, r, admin, visible, domainID, tenantID, search)
			return
		}
		out := make([]map[string]any, 0, len(visible))
		for _, user := range visible {
			out = append(out, s.adminUserJSON(r, user))
		}
		writeJSON(w, http.StatusOK, map[string]any{"users": out})

	case r.Method == http.MethodPost && path == "":
		var req adminCreateUserRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		email := strings.ToLower(strings.TrimSpace(req.Email))
		if email == "" || req.Password == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "email and password required"})
			return
		}
		at := strings.LastIndex(email, "@")
		if at < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid email"})
			return
		}
		domainName := email[at+1:]
		local := email[:at]
		dom, err := s.store.GetDomainByName(r.Context(), domainName)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "domain not found"})
			return
		}
		if !s.adminCanAccessTenant(r, admin, dom.TenantID) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "domain outside tenant"})
			return
		}
		if !s.adminCanManageDomain(r, admin, dom.ID) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "domain outside admin scope"})
			return
		}
		hash, err := s.authn.Hasher.Hash(req.Password)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash failed"})
			return
		}
		u, err := s.store.CreateUser(r.Context(), &storage.User{
			TenantID: dom.TenantID, DomainID: dom.ID,
			Email: email, LocalPart: local, DisplayName: req.DisplayName,
			PasswordHash: hash, AuthSource: "local", QuotaBytes: req.QuotaBytes, Enabled: true,
		})
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		// New accounts can use SCRAM immediately; legacy accounts enroll after
		// a successful TLS XMPP login. No plaintext password is persisted.
		if err := s.authn.EnrollXMPPSCRAM(r.Context(), u, "", req.Password); err != nil {
			s.log.Warn("new account SCRAM enrollment deferred", "user_id", u.ID)
		}
		if s.ms != nil {
			root, _ := s.ms.EnsureUser(email)
			_, _ = s.store.EnsureMailbox(r.Context(), u.ID, "INBOX", root)
			_ = s.store.EnsureDAVDefaults(r.Context(), u.ID)
		}
		writeJSON(w, http.StatusCreated, map[string]any{"id": u.ID, "email": u.Email})

	case strings.HasSuffix(path, "/quota") && r.Method == http.MethodPut:
		id := strings.Trim(strings.TrimSuffix(path, "/quota"), "/")
		var req adminQuotaRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		if s.adminTenantUser(w, r, admin, id) == nil {
			return
		}
		if err := s.store.UpdateUserQuota(r.Context(), id, req.QuotaBytes); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})

	case strings.HasSuffix(path, "/password") && r.Method == http.MethodPut:
		id := strings.Trim(strings.TrimSuffix(path, "/password"), "/")
		var req struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		if len(req.Password) < 8 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password must be at least 8 characters"})
			return
		}
		target := s.adminTenantUser(w, r, admin, id)
		if target == nil {
			return
		}
		if target.AuthSource != "local" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "only local users support password reset"})
			return
		}
		if err := s.authn.SetLocalPassword(r.Context(), id, req.Password); err != nil {
			writeJSON(w, 500, map[string]string{"error": "cannot change password"})
			return
		}

		writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})

	case path != "" && r.Method == http.MethodPatch:
		var req struct {
			Enabled          *bool    `json:"enabled"`
			Roles            []string `json:"roles"`
			DomainIDs        []string `json:"domain_ids"`
			ServiceClassID   *string  `json:"service_class_id"`
			MigrationEnabled *string  `json:"migration_enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		if s.adminTenantUser(w, r, admin, path) == nil {
			return
		}
		if req.Roles != nil {
			for _, role := range storage.ParseRoles(storage.JoinRoles(req.Roles)) {
				if role != storage.RoleUser && role != storage.RoleDomainAdmin && role != storage.RoleTenantAdmin && role != storage.RoleGlobalAdmin && role != storage.RoleSIPSupervisor {
					writeJSON(w, 400, map[string]string{"error": "unsupported role"})
					return
				}
			}
		}
		if req.Enabled != nil {
			if err := s.store.UpdateUserEnabled(r.Context(), path, *req.Enabled); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		}
		if req.Roles != nil {
			if !s.isGlobalAdminUser(admin) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "global admin required to set roles"})
				return
			}
			if err := s.store.UpdateUserRoles(r.Context(), path, storage.JoinRoles(req.Roles)); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		}
		if req.DomainIDs != nil {
			if !s.isGlobalAdminUser(admin) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "global admin required"})
				return
			}
			if err := s.store.SetDomainAdminDomains(r.Context(), path, req.DomainIDs); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		}
		if req.ServiceClassID != nil {
			if err := s.store.UpdateUserServiceClass(r.Context(), path, *req.ServiceClassID); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		}
		if req.MigrationEnabled != nil {
			if err := s.store.UpdateUserMigration(r.Context(), path, *req.MigrationEnabled); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}
