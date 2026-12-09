// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/storage"
)

const pwaSessionPath = "/api/v1/auth/pwa/session"
const pwaRefreshCookie = "__Host-TaygaPWA"

func pwaAuthRequest(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	return r.Header.Get("X-Tayga-Workspace") == "pwa" && err == nil && origin.Scheme == "https" && strings.EqualFold(origin.Host, r.Host)
}

func setPWACookie(w http.ResponseWriter, refreshToken string, expires time.Time) {
	age := -1
	if refreshToken != "" {
		age = max(1, int(time.Until(expires).Seconds()))
	}
	http.SetCookie(w, &http.Cookie{Name: pwaRefreshCookie, Value: refreshToken, Path: "/",
		Expires: expires, MaxAge: age, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
}

func (s *Server) pwaAuthTokens(w http.ResponseWriter, r *http.Request, pair *auth.TokenPair) *auth.TokenPair {
	if pair == nil || !pwaAuthRequest(r) {
		return pair
	}
	w.Header().Set("Cache-Control", "no-store")
	setPWACookie(w, pair.RefreshToken, time.Now().Add(s.authn.Tokens.Cfg.RefreshTokenTTL))
	return &auth.TokenPair{AccessToken: pair.AccessToken, TokenType: pair.TokenType, ExpiresIn: pair.ExpiresIn}
}

func (s *Server) handlePWASession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !pwaAuthRequest(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "origin denied"})
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	cookie, err := r.Cookie(pwaRefreshCookie)
	if err != nil {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeAuthError(w, auth.ErrInvalidToken)
		return
	}
	ctx := r.Context()
	backing, err := s.store.GetOAuthTokenByRefresh(ctx, cookie.Value)
	if r.Method == http.MethodDelete {
		if err == nil {
			err = s.store.DeleteOAuthToken(ctx, backing.ID)
		}
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			writeAuthError(w, err)
			return
		}
		setPWACookie(w, "", time.Time{})
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if errors.Is(err, storage.ErrNotFound) || (err == nil && time.Now().After(backing.RefreshExpiresAt)) {
		writeAuthError(w, auth.ErrInvalidToken)
		return
	}
	if err != nil {
		writeAuthError(w, err)
		return
	}
	user, err := s.store.GetUserByID(ctx, backing.UserID)
	if err != nil || !user.Enabled || backing.AndroidDeviceID.Valid {
		writeAuthError(w, auth.ErrInvalidToken)
		return
	}
	var pair *auth.TokenPair
	remaining := int(time.Until(backing.ExpiresAt).Seconds())
	if remaining > 30 {
		pair = &auth.TokenPair{AccessToken: backing.AccessToken, TokenType: "Bearer", ExpiresIn: remaining}
	} else {
		pair, err = s.authn.Tokens.Refresh(ctx, cookie.Value)
		if err != nil {
			writeAuthError(w, err)
			return
		}
		pair = s.pwaAuthTokens(w, r, pair)
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": pair, "email": user.Email})
}

func (s *Server) handlePWAPasskey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost || !pwaAuthRequest(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "origin denied"})
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if strings.HasSuffix(r.URL.Path, "/begin") {
		var request struct{ Email string }
		if err := decoder.Decode(&request); err != nil || request.Email == "" || len(request.Email) > 254 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid email"})
			return
		}
		options, id, err := s.authn.WebAuthn.BeginPWAPasskey(r.Context(), request.Email)
		if err != nil {
			writeAuthError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"session_id": id, "options": options})
		return
	}
	var request webauthnSessionBody
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid passkey assertion"})
		return
	}
	pair, email, err := s.authn.WebAuthn.FinishPWAPasskey(r.Context(), request.SessionID, request.Credential)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": s.pwaAuthTokens(w, r, pair), "email": email})
}
