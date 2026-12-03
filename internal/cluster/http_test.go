package cluster

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func clusterTLS(t *testing.T) (*tls.Config, *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test cluster CA"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	cert := func(name string, serial int64) tls.Certificate {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		template := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
		der, err := x509.CreateCertificate(rand.Reader, template, ca, &k.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		encodedKey, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		pair, err := tls.X509KeyPair(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encodedKey}))
		if err != nil {
			t.Fatal(err)
		}
		return pair
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert("backend", 2)}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert("frontend", 3)}, RootCAs: pool}
}

func TestHTTPRoutesAuthenticatedAccountOverMutualTLS(t *testing.T) {
	d := testDirectory(t)
	serverTLS, clientTLS := clusterTLS(t)
	account := func(r *http.Request) (string, error) {
		if r.Header.Get("Authorization") != "Bearer verified-test-token" {
			return "", errors.New("bad credentials")
		}
		return "canonical-user-id", nil
	}
	n := Node{ID: "backend", Incarnation: uuid.NewString(), Capacity: 1}
	backend := httptest.NewUnstartedServer(nil)
	backend.TLS = serverTLS
	backend.StartTLS()
	defer backend.Close()
	n.URL = backend.URL
	if err := d.Register(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	b := HTTPBackend{Directory: d, Node: n, Frontends: map[string]bool{"frontend": true}, Account: account}
	var calls int
	h, err := b.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		route, ok := RequestRoute(r.Context())
		if !ok || route.Account != "canonical-user-id" {
			t.Error("missing verified routing context")
		}
		if r.Host != "mail.example.test" {
			t.Errorf("lost public Host: %s", r.Host)
		}
		data, _ := io.ReadAll(r.Body)
		w.Write(data)
	}))
	if err != nil {
		t.Fatal(err)
	}
	backend.Config.Handler = h
	f := HTTPFrontend{Directory: d, Account: account, TLS: clientTLS}
	fh, err := f.Handler()
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(fh)
	defer front.Close()
	for _, path := range []string{TunnelPrefix + "smtp", TunnelPrefix + "imap"} {
		req, _ := http.NewRequest(http.MethodConnect, front.URL+path, nil)
		req.Header.Set("Authorization", "Bearer verified-test-token")
		req.Header.Set(clientAddressHeader, "203.0.113.1:25000")
		response, err := front.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != 403 {
			t.Fatalf("public tunnel exposed: %d", response.StatusCode)
		}
	}
	req, _ := http.NewRequest("POST", front.URL+"/api/v1/mail", strings.NewReader("message body"))
	req.Host = "mail.example.test"
	req.Header.Set("Authorization", "Bearer verified-test-token")
	req.Header.Set(headerAccount, "forged-account")
	req.Header.Set(headerGeneration, "999")
	resp, err := front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(data) != "message body" || calls != 1 {
		t.Fatalf("proxy status=%d body=%s calls=%d", resp.StatusCode, data, calls)
	}
	// An unknown caller cannot choose an account or allocate a route.
	req, _ = http.NewRequest("POST", front.URL+"/api/v1/mail", nil)
	req.Header.Set(headerAccount, "victim")
	resp, err = front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 || calls != 1 {
		t.Fatalf("unauthenticated request: status=%d calls=%d", resp.StatusCode, calls)
	}
	// A certificate-trusted frontend still cannot send an authenticated user
	// with a route for another user or another process incarnation.
	route, err := d.Resolve(context.Background(), "canonical-user-id")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		field, value string
		status       int
	}{
		{headerAccount, "victim", 403},
		{headerIncarnation, uuid.NewString(), 409},
		{headerGeneration, "999", 503},
	} {
		req, _ := http.NewRequest("POST", backend.URL+"/api/v1/mail", nil)
		req.Header.Set("Authorization", "Bearer verified-test-token")
		req.Header.Set(headerAccount, route.Account)
		req.Header.Set(headerNode, route.NodeID)
		req.Header.Set(headerIncarnation, route.Incarnation)
		req.Header.Set(headerGeneration, "1")
		req.Header.Set(tc.field, tc.value)
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: clientTLS}}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		client.CloseIdleConnections()
		if resp.StatusCode != tc.status || calls != 1 {
			t.Fatalf("invalid %s: status=%d calls=%d", tc.field, resp.StatusCode, calls)
		}
	}
}

func TestHTTPRejectsUnsafeConfiguration(t *testing.T) {
	for _, cfg := range []*tls.Config{nil, {}, {InsecureSkipVerify: true, Certificates: []tls.Certificate{{}}}} {
		f := HTTPFrontend{Directory: &Directory{}, Account: func(*http.Request) (string, error) { return "id", nil }, TLS: cfg}
		if _, err := f.Handler(); err == nil {
			t.Fatal("unsafe TLS configuration accepted")
		}
	}
}
