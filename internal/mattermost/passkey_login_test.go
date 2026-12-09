// SPDX-License-Identifier: Apache-2.0
package mattermost

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

func TestMattermostPasskeyLoginAndPersistentSession(t *testing.T) {
	f := setup(t)
	const host = "chat.example.com"
	const origin = "https://" + host
	var err error
	f.api.auth.WebAuthn, err = auth.NewWebAuthnService(f.store, f.api.auth.Tokens, config.MFAConfig{WebAuthn: config.WebAuthnConfig{
		Enabled: true, RPID: host, RPDisplayName: "Tayga Chat", RPOrigins: []string{origin},
	}})
	if err != nil {
		t.Fatal(err)
	}
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: privateKey.X.FillBytes(make([]byte, 32)), -3: privateKey.Y.FillBytes(make([]byte, 32))})
	if err != nil {
		t.Fatal(err)
	}
	keyID := []byte("mattermost-passkey")
	key, err := json.Marshal(webauthn.Credential{ID: keyID, PublicKey: publicKey})
	if err != nil {
		t.Fatal(err)
	}
	user := f.users[0]
	if _, err = f.store.CreateWebAuthnCredential(t.Context(), &storage.WebAuthnCredential{
		UserID: user.ID, CredentialID: storage.EncodeCredentialID(keyID), Name: "Passkey", CredentialJSON: string(key),
	}); err != nil {
		t.Fatal(err)
	}
	probe := f.call(t, "POST", "/users/mfa", "", map[string]string{"login_id": user.Email}, http.StatusOK)
	if probe["mfa_required"] != false {
		t.Fatal("passkey was offered as a TOTP code", probe)
	}
	password := f.call(t, "POST", "/users/login", "", map[string]string{"login_id": user.Email, "password": "secret"}, http.StatusUnauthorized)
	if password["id"] != "tms.mattermost.passkey_required" {
		t.Fatal("password login ignored the passkey", password)
	}
	app := WebApp(t.TempDir(), f.api)
	post := func(stage, requestOrigin string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, origin+"/mattermost/api/v4/users/login/passkey/"+stage, bytes.NewReader(body))
		req.Header.Set("Origin", requestOrigin)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		return w
	}
	credentials := map[string]string{"email": user.Email, "password": "secret"}
	if w := post("begin", "https://foreign.example", credentials); w.Code != http.StatusForbidden {
		t.Fatal("foreign origin can initiate passkey login", w.Code)
	}
	w := post("begin", origin, credentials)
	var begin struct {
		Challenge string
		SessionID string `json:"session_id"`
		Options   struct {
			PublicKey struct{ Challenge string }
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &begin); w.Code != http.StatusOK || err != nil || begin.Options.PublicKey.Challenge == "" || len(w.Result().Cookies()) != 0 {
		t.Fatalf("passkey begin %d %v %s", w.Code, err, w.Body)
	}
	clientData, err := json.Marshal(map[string]string{"type": "webauthn.get", "challenge": begin.Options.PublicKey.Challenge, "origin": origin})
	if err != nil {
		t.Fatal(err)
	}
	rpHash := sha256.Sum256([]byte(host))
	authData := binary.BigEndian.AppendUint32(append(rpHash[:], 0x05), 1) // User presence and verification.
	clientHash := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(bytes.Clone(authData), clientHash[:]...))
	signature, err := ecdsa.SignASN1(rand.Reader, privateKey, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	finish := map[string]any{"challenge": begin.Challenge, "session_id": begin.SessionID, "credential": map[string]any{
		"id": encode(keyID), "rawId": encode(keyID), "type": "public-key", "response": map[string]string{
			"clientDataJSON": encode(clientData), "authenticatorData": encode(authData), "signature": encode(signature),
		},
	}}
	w = post("finish", origin, finish)
	if w.Code != http.StatusOK {
		t.Fatalf("passkey finish %d %s", w.Code, w.Body)
	}
	token := w.Header().Get("Token")
	backing, err := f.store.GetOAuthTokenByAccess(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	session, err := f.api.chat.Session(t.Context(), backing.ID)
	if err != nil || session.ExpiresAt != backing.CreatedAt.Add(60*24*time.Hour).UnixMilli() || !backing.ExpiresAt.Before(time.UnixMilli(session.ExpiresAt)) {
		t.Fatalf("wrong duration for Mattermost and OAuth: %v", err)
	}
	authCookies := 0
	browser := httptest.NewRequest(http.MethodGet, origin+"/mattermost/api/v4/users/me", nil)
	for _, cookie := range w.Result().Cookies() {
		browser.AddCookie(cookie)
		if cookie.Name == "MMAUTHTOKEN" && cookie.Value == token && cookie.Secure && cookie.HttpOnly && cookie.MaxAge >= int((59*24*time.Hour).Seconds()) {
			authCookies++
		}
	}
	if authCookies != 1 {
		t.Fatal("Mattermost cookie would not survive a browser restart")
	}
	if _, err := f.store.DB().Exec(`UPDATE oauth_tokens SET expires_at=? WHERE id=?`, time.Now().Add(-time.Hour), backing.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.api.auth.AuthenticateToken(t.Context(), "", token); err == nil {
		t.Fatal("post-login Mattermost token extended general OAuth access")
	}
	cookieResult := httptest.NewRecorder()
	app.ServeHTTP(cookieResult, browser)
	if cookieResult.Code != http.StatusOK {
		t.Fatal("long-lived browser cookie failed after OAuth access expiry", cookieResult.Code)
	}
	if w := post("finish", origin, finish); w.Code != http.StatusUnauthorized {
		t.Fatal("reused a completed passkey assertion", w.Code)
	}
}
