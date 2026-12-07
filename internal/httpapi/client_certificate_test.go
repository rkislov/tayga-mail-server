package httpapi

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

func TestClientCertificateLoginOverTLS(t *testing.T) {
	f := newFileFixture(t)
	ca, key := newCertificateLoginCA(t)
	otherCA, otherKey := newCertificateLoginCA(t)
	valid, validDigest := certificateLoginLeaf(t, ca, key, "owner@example.com", x509.ExtKeyUsageClientAuth)
	unenrolled, _ := certificateLoginLeaf(t, ca, key, "owner@example.com", x509.ExtKeyUsageClientAuth)
	wrongEmail, wrongDigest := certificateLoginLeaf(t, ca, key, "reader@example.com", x509.ExtKeyUsageClientAuth)
	wrongPurpose, wrongPurposeDigest := certificateLoginLeaf(t, ca, key, "owner@example.com", x509.ExtKeyUsageEmailProtection)
	untrusted, untrustedDigest := certificateLoginLeaf(t, otherCA, otherKey, "owner@example.com", x509.ExtKeyUsageClientAuth)
	caFile := filepath.Join(t.TempDir(), "login-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.ClientCertificateAuthConfig{Enabled: true, CAFile: caFile, Bindings: map[string]string{
		validDigest: f.users[0], wrongDigest: f.users[0], wrongPurposeDigest: f.users[0], untrustedDigest: f.users[0],
	}}
	f.s.cfg.ClientCertificateAuth = cfg
	base := &tls.Config{MinVersion: tls.VersionTLS12}
	secure, err := configureClientCertificateTLS(base, cfg)
	if err != nil || base.ClientAuth != tls.NoClientCert {
		t.Fatalf("CBA must configure a separate HTTPS TLS config: %v", err)
	}
	server := httptest.NewUnstartedServer(f.s.AuthenticationHandler())
	server.TLS = secure
	server.StartTLS()
	t.Cleanup(server.Close)

	withCert := func(cert tls.Certificate) *http.Client {
		transport := server.Client().Transport.(*http.Transport).Clone()
		transport.TLSClientConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return &cert, nil
		}
		t.Cleanup(transport.CloseIdleConnections)
		return &http.Client{Transport: transport}
	}
	call := func(client *http.Client, method, path, body string, status int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		reply, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer reply.Body.Close()
		data, err := io.ReadAll(reply.Body)
		if err != nil || reply.StatusCode != status {
			t.Fatalf("%s %s got %d %q, want %d, error %v", method, path, reply.StatusCode, data, status, err)
		}
		return data
	}
	const endpoint = "/api/v1/auth/certificate"
	password := call(server.Client(), "POST", "/api/v1/auth/login", `{"email":"owner@example.com","password":"test-secret"}`, 200)
	if !strings.Contains(string(password), "access_token") {
		t.Fatal("password login stopped working without a client certificate")
	}
	call(server.Client(), "POST", endpoint, "", 401)
	for _, cert := range []tls.Certificate{unenrolled, wrongEmail} {
		call(withCert(cert), "POST", endpoint, "", 401)
	}
	for _, rejected := range []tls.Certificate{untrusted, wrongPurpose} {
		response, err := withCert(rejected).Post(server.URL+endpoint, "application/json", nil)
		if err == nil {
			response.Body.Close()
			t.Fatal("an untrusted or unsuitable certificate passed TLS verification")
		}
	}
	client := withCert(valid)
	data := call(client, "POST", endpoint, "", 200)
	var login auth.LoginResult
	if err := json.Unmarshal(data, &login); err != nil || login.Tokens == nil || login.UserEmail != "owner@example.com" {
		t.Fatalf("unexpected result for enrolled certificate, decode error %v", err)
	}
	secret, err := auth.GenerateTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.store.UpsertUserMFA(t.Context(), &storage.UserMFA{UserID: f.users[0], TOTPEnabled: true, TOTPSecret: secret}); err != nil {
		t.Fatal(err)
	}
	data = call(client, "POST", endpoint, "", 200)
	login = auth.LoginResult{}
	if err := json.Unmarshal(data, &login); err != nil || !login.MFARequired || login.Tokens != nil || login.Challenge == "" ||
		len(login.Methods) != 1 || login.Methods[0] != "totp" {
		t.Fatalf("certificate must preserve the configured second factor, decode error %v", err)
	}
	if err := f.s.store.SetClientCertificatePolicy(t.Context(), f.users[0], false); err != nil {
		t.Fatal(err)
	}
	call(client, "POST", endpoint, "", http.StatusUnauthorized)
	plain := httptest.NewRequest(http.MethodPost, endpoint, nil)
	plain.Header.Set("X-SSL-Client-Verify", "SUCCESS")
	plain.Header.Set("X-SSL-Client-Cert", validDigest)
	response := httptest.NewRecorder()
	f.s.AuthenticationHandler().ServeHTTP(response, plain)
	if response.Code != http.StatusNotFound {
		t.Fatalf("HTTP or certificate headers must not authenticate, got %d", response.Code)
	}
}

func newCertificateLoginCA(t *testing.T) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "CBA test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageCertSign,
		IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return ca, key
}

func certificateLoginLeaf(t *testing.T, ca *x509.Certificate, issuer *ecdsa.PrivateKey, email string, usage x509.ExtKeyUsage) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: email},
		NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, EmailAddresses: []string{email},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, key.Public(), issuer)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(der)
	return tls.Certificate{Certificate: [][]byte{der, ca.Raw}, PrivateKey: key}, hex.EncodeToString(digest[:])
}
