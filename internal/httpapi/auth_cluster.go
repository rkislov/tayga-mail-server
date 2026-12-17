package httpapi

import (
	"github.com/tayga/tms/internal/auth"
	"net/http"
)

// AuthenticationHandler starts no workers and never opens shared file storage.
// Tokens, challenges, WebAuthn ceremonies and OIDC state are shared in SQL.
func (s *Server) AuthenticationHandler() http.Handler {
	mux := http.NewServeMux()
	s.mountAuthenticationRoutes(mux)
	s.mountAndroidRoutes(mux)
	return auth.AndroidWorkspace(s.store, mux)
}

func (s *Server) mountAuthenticationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("/api/v1/auth/corporate/", s.handleCorporate)
	mux.HandleFunc("/api/v1/auth/certificate", s.handleClientCertificateLogin)
	mux.HandleFunc("/api/v1/auth/mfa/verify", s.handleMFAVerify)
	mux.HandleFunc("/api/v1/auth/token", s.handleToken)
	mux.HandleFunc(pwaSessionPath, s.handlePWASession)
	mux.HandleFunc("/api/v1/auth/pwa/passkey/begin", s.handlePWAPasskey)
	mux.HandleFunc("/api/v1/auth/pwa/passkey/finish", s.handlePWAPasskey)
	mux.HandleFunc("/api/v1/auth/mfa/setup", s.handleMFASetup)
	mux.HandleFunc("/api/v1/auth/mfa/confirm", s.handleMFAConfirm)
	mux.HandleFunc("/api/v1/auth/mfa/disable", s.handleMFADisable)
	mux.HandleFunc("/api/v1/auth/webauthn/register/begin", s.handleWebAuthnRegisterBegin)
	mux.HandleFunc("/api/v1/auth/webauthn/register/finish", s.handleWebAuthnRegisterFinish)
	mux.HandleFunc("/api/v1/auth/webauthn/login/begin", s.handleWebAuthnLoginBegin)
	mux.HandleFunc("/api/v1/auth/webauthn/login/finish", s.handleWebAuthnLoginFinish)
	mux.HandleFunc("/api/v1/auth/webauthn/credentials", s.handleWebAuthnCredentials)
	mux.HandleFunc("/api/v1/auth/webauthn/credentials/", s.handleWebAuthnCredentials)
	mux.HandleFunc("/api/v1/auth/oidc/", s.handleOIDCRoutes)
}
