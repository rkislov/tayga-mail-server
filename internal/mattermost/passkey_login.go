// SPDX-License-Identifier: Apache-2.0
package mattermost

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

//go:embed passkey_login.html
var passkeyLoginPage []byte

//go:embed passkey_login.js
var passkeyLoginScript []byte

func (s *API) passkeyLogin(w http.ResponseWriter, r *http.Request, finish bool) {
	if r.Method != http.MethodPost {
		wrongMethod(w)
		return
	}
	if !isWebAppRequest(r) || r.Header.Get("Origin") == "" || !sameOrigin(r) {
		fail(w, 403, "api.origin", "Откройте страницу входа Mattermost на сервере Tayga.")
		return
	}
	if !s.auth.WebAuthn.Enabled() {
		fail(w, 404, "tms.mattermost.passkey_unavailable", "Вход с ключом доступа недоступен.")
		return
	}
	if finish {
		var input struct {
			Challenge  string          `json:"challenge"`
			SessionID  string          `json:"session_id"`
			Credential json.RawMessage `json:"credential"`
		}
		if !decode(w, r, &input) {
			return
		}
		pair, err := s.auth.WebAuthn.FinishLogin(r.Context(), input.Challenge, input.SessionID, input.Credential)
		if err != nil {
			fail(w, 401, "tms.mattermost.passkey_invalid", "Не удалось подтвердить ключ. Начните вход заново.")
			return
		}
		s.completeLogin(w, r, pair.AccessToken, "")
		return
	}
	var input struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !decode(w, r, &input) {
		return
	}
	result, err := s.auth.LoginWithPassword(r.Context(), strings.TrimSpace(input.Email), input.Password)
	if err != nil {
		fail(w, 401, "tms.mattermost.passkey_login", "Не удалось выполнить вход. Проверьте адрес и пароль.")
		return
	}
	if !slices.Contains(result.Methods, "webauthn") {
		if result.Tokens != nil {
			_ = s.auth.Tokens.RevokeAccess(r.Context(), result.Tokens.AccessToken)
		}
		fail(w, 401, "tms.mattermost.passkey_missing", "Для этого аккаунта не настроен ключ доступа. Вернитесь к обычному входу.")
		return
	}
	options, sessionID, err := s.auth.WebAuthn.BeginLogin(r.Context(), result.Challenge, true)
	if err != nil {
		fail(w, 401, "tms.mattermost.passkey_begin", "Не удалось начать проверку ключа доступа.")
		return
	}
	write(w, 200, map[string]any{"challenge": result.Challenge, "session_id": sessionID, "options": options})
}
