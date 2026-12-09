// SPDX-License-Identifier: Apache-2.0
package httpapi_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/httpapi"
	"github.com/tayga/tms/internal/storage"
)

func TestPWAPasskeyAndCookieSession(t *testing.T) {
	const host = "pwa.example.test"
	const origin = "https://" + host
	const sessionPath = "/api/v1/auth/pwa/session"
	cfg := config.Default()
	cfg.MFA.WebAuthn = config.WebAuthnConfig{Enabled: true, RPID: host, RPDisplayName: "Tayga", RPOrigins: []string{origin}}
	ctx := t.Context()
	store, err := storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "pwa.db")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	tenant, err := store.CreateTenant(ctx, "PWA")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.CreateDomain(ctx, tenant.ID, host)
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "owner@" + host, LocalPart: "owner", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	layer := auth.NewLayer(store, cfg.LDAP, cfg.MFA, cfg.OIDC)
	server := httpapi.New(cfg, slog.Default(), store, layer, nil, nil, nil).AuthenticationHandler()
	call := func(method, path, requestOrigin string, cookie *http.Cookie, data any, status int) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(method, origin+path, bytes.NewReader(body))
		request.Header.Set("Origin", requestOrigin)
		request.Header.Set("X-Tayga-Workspace", "pwa")
		if cookie != nil {
			request.AddCookie(cookie)
		}
		result := httptest.NewRecorder()
		server.ServeHTTP(result, request)
		if result.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, result.Code, status, result.Body)
		}
		return result
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: key.X.FillBytes(make([]byte, 32)), -3: key.Y.FillBytes(make([]byte, 32))})
	if err != nil {
		t.Fatal(err)
	}
	id := []byte("pwa-passkey")
	credential, err := json.Marshal(webauthn.Credential{ID: id, PublicKey: publicKey})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateWebAuthnCredential(ctx, &storage.WebAuthnCredential{UserID: user.ID, CredentialID: storage.EncodeCredentialID(id), Name: "PWA", CredentialJSON: string(credential)}); err != nil {
		t.Fatal(err)
	}
	begin := call("POST", "/api/v1/auth/pwa/passkey/begin", origin, nil, map[string]string{"email": user.Email}, 200)
	var assertion struct {
		SessionID string `json:"session_id"`
		Options   struct {
			PublicKey struct{ Challenge, UserVerification string }
		}
	}
	if err := json.Unmarshal(begin.Body.Bytes(), &assertion); err != nil || assertion.Options.PublicKey.UserVerification != "required" {
		t.Fatalf("missing verification requirement: %s", begin.Body)
	}
	clientData, err := json.Marshal(map[string]string{"type": "webauthn.get", "challenge": assertion.Options.PublicKey.Challenge, "origin": origin})
	if err != nil {
		t.Fatal(err)
	}
	rpHash := sha256.Sum256([]byte(host))
	authData := binary.BigEndian.AppendUint32(append(rpHash[:], 0x05), 1)
	clientHash := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(bytes.Clone(authData), clientHash[:]...))
	signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	finish := map[string]any{"session_id": assertion.SessionID, "credential": map[string]any{"id": encode(id), "rawId": encode(id), "type": "public-key", "response": map[string]string{
		"clientDataJSON": encode(clientData), "authenticatorData": encode(authData), "signature": encode(signature),
	}}}
	response := call("POST", "/api/v1/auth/pwa/passkey/finish", origin, nil, finish, 200)
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].MaxAge < 29*86400 || cookies[0].Path != "/" {
		t.Fatal("missing persistent PWA cookie")
	}
	cookie := cookies[0]
	if bytes.Contains(response.Body.Bytes(), []byte(cookie.Value)) {
		t.Fatal("refresh token accessible to PWA JavaScript")
	}
	call("POST", "/api/v1/auth/pwa/passkey/finish", origin, nil, finish, 401)
	call("POST", sessionPath, "https://other.example.test", cookie, nil, 403)
	if resumed := call("POST", sessionPath, origin, cookie, nil, 200); len(resumed.Result().Cookies()) != 0 {
		t.Fatal("reload rotated a still-valid access token")
	}
	backing, err := store.GetOAuthTokenByRefresh(ctx, cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`UPDATE oauth_tokens SET expires_at=? WHERE id=?`, time.Now().Add(-time.Hour), backing.ID); err != nil {
		t.Fatal(err)
	}
	result := call("POST", sessionPath, origin, cookie, nil, 200)
	rotated := result.Result().Cookies()
	if len(rotated) != 1 || rotated[0].Value == cookie.Value || bytes.Contains(result.Body.Bytes(), []byte(rotated[0].Value)) {
		t.Fatal("access renewal failed to rotate the protected refresh cookie")
	}
	call("POST", sessionPath, origin, cookie, nil, 401)
	call("DELETE", sessionPath, origin, rotated[0], nil, 204)
	call("POST", sessionPath, origin, rotated[0], nil, 401)
}
