package httpapi

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"software.sslmate.com/src/go-pkcs12"
)

func TestAdminMobileClientCertificateLifecycle(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	if err := f.s.store.UpdateUserRoles(ctx, f.users[0], storage.RoleGlobalAdmin); err != nil {
		t.Fatal(err)
	}
	cfg := testMobileCertificateIssuerConfig(t)
	tlsCfg, err := configureClientCertificateTLS(&tls.Config{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.s.cfg.ClientCertificateAuth = cfg
	f.s.clientCertificateIssuer, err = loadClientCertificateIssuer(cfg, tlsCfg.ClientCAs)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(f.s.Handler())
	server.TLS = tlsCfg
	server.StartTLS()
	t.Cleanup(server.Close)

	call := func(client *http.Client, token, method, path, body string, status int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		reply, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer reply.Body.Close()
		data, err := io.ReadAll(reply.Body)
		if err != nil || reply.StatusCode != status || reply.Header.Get("Cache-Control") != "no-store" && status < 400 {
			t.Fatalf("%s %s: got status %d, want %d, read error %v", method, path, reply.StatusCode, status, err)
		}
		return data
	}
	admin := f.tokens[0]
	api := server.Client()
	accountEndpoint := "/api/v1/admin/users/" + f.users[1] + "/client-certificates"
	const authEndpoint = "/api/v1/auth/certificate"
	const androidDevice = `{"platform":"android","label":"Work phone"}`
	const appleDevice = `{"platform":"ios","label":"Work iPhone"}`
	call(api, f.tokens[2], http.MethodGet, accountEndpoint, "", http.StatusForbidden)
	call(api, admin, http.MethodPost, accountEndpoint, androidDevice, http.StatusConflict)
	call(api, admin, http.MethodPatch, accountEndpoint, `{"enabled":true}`, http.StatusNoContent)
	call(api, admin, http.MethodPost, accountEndpoint, `{"platform":"invalid","label":"Device"}`, http.StatusBadRequest)
	issue := func(device string) mobileCertificateBundle {
		t.Helper()
		var bundle mobileCertificateBundle
		if err := json.Unmarshal(call(api, admin, http.MethodPost, accountEndpoint, device, http.StatusCreated), &bundle); err != nil {
			t.Fatal("invalid bundle response")
		}
		return bundle
	}
	android, apple := issue(androidDevice), issue(appleDevice)
	if android.Password == apple.Password || len(android.Password) != 32 || len(apple.Password) != 32 ||
		!strings.HasSuffix(android.Filename, ".p12") || !strings.HasSuffix(apple.Filename, ".mobileconfig") {
		t.Fatal("missing device-specific packages or passwords")
	}
	if bytes.Contains(apple.Content, []byte(apple.Password)) || bytes.Contains(apple.Content, []byte("<key>Password</key>")) ||
		!bytes.Contains(apple.Content, []byte("com.apple.security.pkcs12")) {
		t.Fatal("Apple profile must contain an encrypted identity and no password")
	}
	var profile struct {
		Items []struct {
			Identity string `xml:"data"`
		} `xml:"dict>array>dict"`
	}
	if err := xml.Unmarshal(apple.Content, &profile); err != nil || len(profile.Items) != 1 {
		t.Fatalf("invalid Apple configuration profile: %v", err)
	}
	applePKCS12, err := base64.StdEncoding.DecodeString(profile.Items[0].Identity)
	if err != nil {
		t.Fatalf("invalid Apple identity payload: %v", err)
	}

	certificateClient := func(content []byte, password string) *http.Client {
		t.Helper()
		if _, _, _, err := pkcs12.DecodeChain(content, "wrong-password"); err == nil {
			t.Fatal("mobile identity opened with the wrong password")
		}
		key, leaf, chain, err := pkcs12.DecodeChain(content, password)
		if err != nil || len(chain) != 2 || len(leaf.EmailAddresses) != 1 || leaf.EmailAddresses[0] != "reader@example.com" {
			t.Fatalf("mobile identity lacks its certificate, key or full issuing chain: %v", err)
		}
		cert := tls.Certificate{Certificate: [][]byte{leaf.Raw, chain[0].Raw, chain[1].Raw}, PrivateKey: key}
		transport := api.Transport.(*http.Transport).Clone()
		transport.TLSClientConfig.Certificates = []tls.Certificate{cert}
		t.Cleanup(transport.CloseIdleConnections)
		return &http.Client{Transport: transport}
	}
	androidClient := certificateClient(android.Content, android.Password)
	appleClient := certificateClient(applePKCS12, apple.Password)
	for _, client := range []*http.Client{androidClient, appleClient} {
		var login auth.LoginResult
		if err := json.Unmarshal(call(client, "", http.MethodPost, authEndpoint, "", http.StatusOK), &login); err != nil ||
			login.UserEmail != "reader@example.com" || login.Tokens == nil {
			t.Fatal("issued client certificate did not authenticate the enrolled account")
		}
	}
	view := call(api, admin, http.MethodGet, accountEndpoint, "", http.StatusOK)
	if bytes.Contains(view, []byte(android.Password)) || bytes.Contains(view, []byte(apple.Password)) {
		t.Fatal("management response exposed a previously issued password")
	}
	other := "/api/v1/admin/users/" + f.users[2] + "/client-certificates"
	call(api, admin, http.MethodDelete, other+"/"+android.Certificate.Fingerprint, "", http.StatusNotFound)
	call(api, admin, http.MethodDelete, accountEndpoint+"/"+android.Certificate.Fingerprint, "", http.StatusNoContent)
	call(androidClient, "", http.MethodPost, authEndpoint, "", http.StatusUnauthorized)
	call(appleClient, "", http.MethodPost, authEndpoint, "", http.StatusOK)
	call(api, admin, http.MethodPatch, accountEndpoint, `{"enabled":false}`, http.StatusNoContent)
	call(appleClient, "", http.MethodPost, authEndpoint, "", http.StatusUnauthorized)
	call(api, admin, http.MethodPatch, accountEndpoint, `{"enabled":true}`, http.StatusNoContent)
	call(appleClient, "", http.MethodPost, authEndpoint, "", http.StatusUnauthorized)
}

func testMobileCertificateIssuerConfig(t *testing.T) config.ClientCertificateAuthConfig {
	t.Helper()
	root, rootKey := newCertificateLoginCA(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "Tayga mobile issuing CA"},
		NotBefore: root.NotBefore, NotAfter: root.NotAfter,
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, issuer, root, key.Public(), rootKey)
	if err != nil {
		t.Fatal(err)
	}
	keyBytes, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, kind string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	return config.ClientCertificateAuthConfig{
		Enabled: true, CAFile: write("trust.pem", "CERTIFICATE", root.Raw),
		IssuerCertFile: write("issuer.pem", "CERTIFICATE", der),
		IssuerKeyFile:  write("issuer.key", "PRIVATE KEY", keyBytes),
	}
}
