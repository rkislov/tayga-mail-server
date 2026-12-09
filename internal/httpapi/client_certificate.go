package httpapi

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

func configureClientCertificateTLS(base *tls.Config, cfg config.ClientCertificateAuthConfig) (*tls.Config, error) {
	if !cfg.Enabled {
		return base, nil
	}
	if base == nil {
		return nil, fmt.Errorf("client_certificate_auth requires a configured HTTPS server certificate")
	}
	ca, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("client_certificate_auth: read CA file: %w", err)
	}
	roots := x509.NewCertPool()
	count := 0
	for len(bytes.TrimSpace(ca)) != 0 {
		block, remaining := pem.Decode(ca)
		if block == nil || block.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("client_certificate_auth: ca_file must contain PEM CA certificates")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.IsCA || (cert.KeyUsage != 0 && cert.KeyUsage&x509.KeyUsageCertSign == 0) {
			return nil, fmt.Errorf("client_certificate_auth: ca_file contains an invalid CA certificate")
		}
		roots.AddCert(cert)
		count++
		ca = remaining
	}
	if count == 0 {
		return nil, fmt.Errorf("client_certificate_auth: ca_file contains no CA certificates")
	}
	result := base.Clone()
	result.ClientAuth = tls.VerifyClientCertIfGiven
	result.ClientCAs = roots
	return result, nil
}

func verifiedClientIdentity(state *tls.ConnectionState, now time.Time) *x509.Certificate {
	if state == nil || !state.HandshakeComplete || len(state.PeerCertificates) == 0 {
		return nil
	}
	leaf := state.PeerCertificates[0]
	if leaf.IsCA || !slices.Contains(leaf.ExtKeyUsage, x509.ExtKeyUsageClientAuth) ||
		(leaf.KeyUsage != 0 && leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0) {
		return nil
	}
	for _, chain := range state.VerifiedChains {
		if len(chain) > 0 && chain[0].Equal(leaf) && !slices.ContainsFunc(chain, func(cert *x509.Certificate) bool {
			return now.Before(cert.NotBefore) || now.After(cert.NotAfter)
		}) {
			return leaf
		}
	}
	return nil
}

func (s *Server) handleClientCertificateLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cfg := s.cfg.ClientCertificateAuth
	enabled := cfg.Enabled && r.TLS != nil
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]bool{"enabled": enabled})
		return
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "GET, POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !enabled {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "certificate login is unavailable"})
		return
	}
	leaf := verifiedClientIdentity(r.TLS, time.Now())
	if leaf == nil {
		writeAuthError(w, auth.ErrInvalidCredentials)
		return
	}
	fingerprint := sha256.Sum256(leaf.Raw)
	digest := hex.EncodeToString(fingerprint[:])
	ctx := r.Context()
	userID, authorized, err := s.store.ClientCertificateUser(ctx, digest, time.Now().Unix())
	if errors.Is(err, storage.ErrNotFound) {
		userID = cfg.Bindings[digest]
		if userID != "" {
			var policy storage.ClientCertificatePolicy
			policy, err = s.store.ClientCertificatePolicy(ctx, userID)
			authorized = policy.Revision == 0 || policy.Enabled
		}
	}
	if errors.Is(err, storage.ErrNotFound) || (err == nil && !authorized) {
		writeAuthError(w, auth.ErrInvalidCredentials)
		return
	}
	if err != nil {
		s.log.Error("client certificate enrollment lookup failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "certificate login is temporarily unavailable"})
		return
	}
	result, err := s.authn.LoginWithVerifiedClientCertificate(r.Context(), userID, leaf)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	if s.siem != nil {
		s.siem.EmitAuth(true, result.UserEmail, requestIP(r), "web client certificate")
	}
	result.Tokens = s.pwaAuthTokens(w, r, result.Tokens)
	writeJSON(w, http.StatusOK, result)
}
