package httpapi

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/storage"
)

const androidAdminPath = "/api/v1/admin/android-devices"

func (s *Server) mountAndroidRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/android/enroll", s.enrollAndroid)
	mux.HandleFunc("POST /api/v1/android/check-in", s.checkInAndroid)
	mux.HandleFunc("POST /api/v1/android/module-session", s.androidModuleSession)
	mux.HandleFunc("GET /api/v1/android/module-bootstrap", s.androidModuleBootstrap)
	mux.HandleFunc("POST /api/v1/android/logout", s.logoutAndroid)
	mux.HandleFunc("GET "+androidAdminPath, s.listAndroidDevices)
	mux.HandleFunc("POST "+androidAdminPath, s.inviteAndroidDevice)
	mux.HandleFunc("POST "+androidAdminPath+"/{id}", s.manageAndroidDevice)
}

func readAndroidJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(dst); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return false
	}
	return true
}

func (s *Server) enrollAndroid(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Invite     string `json:"invite"`
		Credential string `json:"credential"`
		storage.AndroidDeviceInfo
	}
	if !readAndroidJSON(w, r, &req) {
		return
	}
	if !auth.AndroidCredentialPattern.MatchString(req.Invite) ||
		!auth.AndroidCredentialPattern.MatchString(req.Credential) ||
		req.Invite == req.Credential || !validAndroidInfo(req.AndroidDeviceInfo) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid enrollment"})
		return
	}
	if err := s.store.EnrollAndroidDevice(r.Context(), req.Invite, req.Credential, req.AndroidDeviceInfo); err != nil {
		writeAndroidStoreError(w, err, http.StatusForbidden, "invalid or expired invitation")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) checkInAndroid(w http.ResponseWriter, r *http.Request) {
	var info storage.AndroidDeviceInfo
	if !readAndroidJSON(w, r, &info) {
		return
	}
	if !validAndroidInfo(info) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid device information"})
		return
	}
	credential, hasScheme := strings.CutPrefix(r.Header.Get("Authorization"), "TaygaDevice ")
	if !hasScheme || !auth.AndroidCredentialPattern.MatchString(credential) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown device"})
		return
	}
	device, err := s.store.CheckInAndroidDevice(r.Context(), credential, info)
	if err != nil {
		writeAndroidStoreError(w, err, http.StatusUnauthorized, "unknown device")
		return
	}
	status := device.Status
	policy := struct {
		storage.AndroidPolicy
		AllowScreenCapture bool `json:"allow_screen_capture"`
	}{AndroidPolicy: device.AndroidPolicy}
	if status == "active" {
		user, err := s.store.GetUserByID(r.Context(), device.UserID)
		if err != nil {
			writeAndroidStoreError(w, err, http.StatusUnauthorized, "unknown device")
			return
		}
		if user.Enabled {
			policy.AllowScreenCapture = s.userCoS(r, user).Features[cosMobileScreenCapture]
		} else {
			status = "blocked"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": status, "policy": policy})
}

func (s *Server) androidModuleBootstrap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if auth.AndroidDeviceID(r.Context()) == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write([]byte(`<!doctype html><meta name="viewport" content="width=device-width, initial-scale=1"><title>Tayga Workspace</title>`))
}

func (s *Server) androidModuleSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if auth.AndroidDeviceID(r.Context()) == "" {
		writeAuthError(w, auth.ErrInvalidToken)
		return
	}
	user, err := s.userFromBearer(r)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	pair, err := s.authn.Tokens.IssueTokens(r.Context(), user.ID)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pair)
}

func (s *Server) logoutAndroid(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := auth.AndroidDeviceID(r.Context())
	if id == "" {
		writeAuthError(w, auth.ErrInvalidToken)
		return
	}
	if _, err := s.userFromBearer(r); err != nil {
		writeAuthError(w, err)
		return
	}
	if err := s.store.DeleteAndroidTokens(r.Context(), id); err != nil {
		writeAndroidStoreError(w, err, http.StatusNotFound, "device not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func validAndroidInfo(info storage.AndroidDeviceInfo) bool {
	return info.OSVersion != "" && len(info.OSVersion) <= 40 &&
		info.AppVersion != "" && len(info.AppVersion) <= 40 && len(info.Model) <= 160
}

func (s *Server) listAndroidDevices(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	admin, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	devices, err := s.store.ListAndroidDevices(r.Context())
	if err != nil {
		writeAndroidStoreError(w, err, http.StatusNotFound, "device not found")
		return
	}
	type row struct {
		*storage.AndroidDevice
		Email              string `json:"email"`
		AllowScreenCapture bool   `json:"allow_screen_capture"`
	}
	result := []row{}
	type userPolicy struct {
		email              string
		allowScreenCapture bool
	}
	users := map[string]userPolicy{}
	for _, device := range devices {
		if _, lookedUp := users[device.UserID]; !lookedUp {
			target, err := s.store.GetUserByID(r.Context(), device.UserID)
			if err != nil && !errors.Is(err, storage.ErrNotFound) {
				writeAndroidStoreError(w, err, http.StatusNotFound, "user not found")
				return
			}
			if err == nil && s.adminCanManageUser(r, admin, target) {
				users[device.UserID] = userPolicy{
					email: target.Email, allowScreenCapture: s.userCoS(r, target).Features[cosMobileScreenCapture],
				}
			} else {
				users[device.UserID] = userPolicy{}
			}
		}
		if user := users[device.UserID]; user.email != "" {
			result = append(result, row{device, user.email, user.allowScreenCapture})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": result})
}

func (s *Server) inviteAndroidDevice(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	admin, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var req struct {
		Email string `json:"email"`
		Label string `json:"label"`
	}
	if !readAndroidJSON(w, r, &req) {
		return
	}
	req.Email, req.Label = strings.TrimSpace(req.Email), strings.TrimSpace(req.Label)
	if req.Email == "" || req.Label == "" || utf8.RuneCountInString(req.Label) > 80 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "email and device name required"})
		return
	}
	user, err := s.store.GetUserByEmail(r.Context(), req.Email)
	if err != nil {
		writeAndroidStoreError(w, err, http.StatusNotFound, "user not found")
		return
	}
	if !user.Enabled || !s.adminCanManageUser(r, admin, user) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
		return
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		writeAndroidStoreError(w, err, http.StatusNotFound, "user not found")
		return
	}
	invite := base64.RawURLEncoding.EncodeToString(secret[:])
	now := time.Now()
	device := storage.AndroidDevice{ID: storage.NewID(), UserID: user.ID, Label: req.Label,
		CreatedAt: now.Unix(), InviteExpiresAt: now.Add(30 * time.Minute).Unix(), UpdatedBy: admin.Email}
	if err := s.store.CreateAndroidInvite(r.Context(), device, invite); err != nil {
		writeAndroidStoreError(w, err, http.StatusNotFound, "user not found")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": device.ID, "invite": invite, "expires_at": device.InviteExpiresAt})
}

func (s *Server) manageAndroidDevice(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	admin, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	device, err := s.store.GetAndroidDevice(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAndroidStoreError(w, err, http.StatusNotFound, "device not found")
		return
	}
	user, err := s.store.GetUserByID(r.Context(), device.UserID)
	if err != nil {
		writeAndroidStoreError(w, err, http.StatusNotFound, "device not found")
		return
	}
	if !s.adminCanManageUser(r, admin, user) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "device not found"})
		return
	}
	var req struct {
		Action  string                 `json:"action"`
		Confirm string                 `json:"confirm_device_id"`
		Policy  *storage.AndroidPolicy `json:"policy"`
	}
	if !readAndroidJSON(w, r, &req) {
		return
	}
	status, policy := device.Status, device.AndroidPolicy
	switch {
	case req.Action == "block" && status == "active":
		status = "blocked"
	case req.Action == "unblock" && status == "blocked":
		status = "active"
	case req.Action == "revoke_invite" && status == "invited":
		status = "revoked"
	case req.Action == "wipe" && (status == "active" || status == "blocked") && req.Confirm == device.ID:
		status = "wipe_pending"
	case req.Action == "cancel_wipe" && status == "wipe_pending":
		status = "blocked"
	case req.Action == "policy" && (status == "active" || status == "blocked" || status == "invited") &&
		req.Policy != nil && req.Policy.IdleSeconds >= 30 && req.Policy.IdleSeconds <= 1800:
		policy = *req.Policy
	default:
		writeJSON(w, http.StatusConflict, map[string]string{"error": "invalid action, confirmation or policy for current device state"})
		return
	}
	if err := s.store.ChangeAndroidDevice(r.Context(), device, status, admin.Email, policy); err != nil {
		writeAndroidStoreError(w, err, http.StatusConflict, "device changed; reload and retry")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeAndroidStoreError(w http.ResponseWriter, err error, code int, message string) {
	if !errors.Is(err, storage.ErrNotFound) {
		code, message = http.StatusServiceUnavailable, "device service unavailable"
	}
	writeJSON(w, code, map[string]string{"error": message})
}
