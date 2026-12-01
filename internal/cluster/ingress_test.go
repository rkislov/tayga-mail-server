package cluster

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIngressDoesNotTransferAccountsOrNeedWorkspace(t *testing.T) {
	d := testDirectory(t)
	ctx := context.Background()
	a := register(t, d, "a", 1)
	workspace, err := d.Resolve(ctx, "service:workspace")
	if err != nil {
		t.Fatal(err)
	}
	b := register(t, d, "b", 1)
	seen := map[string]bool{}
	for range 100 {
		r, err := d.Ingress(ctx)
		if err != nil {
			t.Fatal(err)
		}
		seen[r.NodeID] = true
		if err = d.CheckIngress(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 2 {
		t.Fatal("ingress did not use both live backends")
	}
	expire(t, d, a)
	for range 10 {
		r, err := d.Ingress(ctx)
		if err != nil || r.NodeID != b.ID {
			t.Fatalf("healthy ingress unavailable: %+v %v", r, err)
		}
	}
	if _, err = d.Resolve(ctx, workspace.Account); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("workspace transferred without fencing: %v", err)
	}
	var count int
	if err = d.DB.QueryRow(`SELECT count(*) FROM dynamic_cluster_accounts`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("ingress allocated persistent accounts: %d %v", count, err)
	}
	if err = d.Drain(ctx, b.ID, b.Incarnation); err != nil {
		t.Fatal(err)
	}
	if _, err = d.Ingress(ctx); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("draining node accepted new session: %v", err)
	}
}

func TestIngressGuardCannotBeUsedForApplicationOrMailboxAccess(t *testing.T) {
	d := testDirectory(t)
	n := register(t, d, "backend", 1)
	route, err := d.Ingress(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		enabled      bool
		generation   int64
		incarnation  string
		want         int
	}{
		{"CONNECT", TunnelPrefix + "smtp", true, 1, n.Incarnation, 204},
		{"CONNECT", TunnelPrefix + "submission", true, 1, n.Incarnation, 204},
		{"CONNECT", TunnelPrefix + "sieve", true, 1, n.Incarnation, 204},
		{"GET", "/api/v1/mail/mailboxes", true, 1, n.Incarnation, 403},
		{"CONNECT", TunnelPrefix + "imap", true, 1, n.Incarnation, 403},
		{"CONNECT", TunnelPrefix + "smtp", false, 1, n.Incarnation, 403},
		{"CONNECT", TunnelPrefix + "smtp", true, 2, n.Incarnation, 503},
		{"CONNECT", TunnelPrefix + "smtp", true, 1, "old-incarnation", 409},
	} {
		guard := HTTPBackend{Directory: d, Node: n, Frontends: map[string]bool{"frontend": true}, AllowMailIngress: tc.enabled, Account: func(*http.Request) (string, error) { return MailIngressAccount, nil }}
		h, err := guard.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodGet, "https://backend"+tc.path, nil)
		r.Method = tc.method
		r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{Subject: pkix.Name{CommonName: "frontend"}}}}}
		proof := route
		proof.Generation = tc.generation
		proof.Incarnation = tc.incarnation
		SetRouteHeaders(r.Header, proof)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("%s %s: got %d want %d", tc.method, tc.path, w.Code, tc.want)
		}
	}
	if err = d.Fence(context.Background(), n.ID, n.Incarnation, "test VM off"); err != nil {
		t.Fatal(err)
	}
	if err = d.CheckIngress(context.Background(), route); !errors.Is(err, ErrStale) {
		t.Fatalf("fenced ingress accepted: %v", err)
	}
}

func TestAuthIngressOnlyGrantsAuthenticationRoutes(t *testing.T) {
	d := testDirectory(t)
	n := register(t, d, "auth-backend", 1)
	route, err := d.AuthIngress(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if route.Account != AuthIngressAccount {
		t.Fatalf("wrong auth account: %+v", route)
	}
	for _, tc := range []struct {
		method, path string
		enabled      bool
		generation   int64
		want         int
	}{
		{"POST", "/api/v1/auth/login", true, 1, 204},
		{"GET", "/api/v1/auth/oidc/test/callback", true, 1, 204},
		{"POST", "/api/v1/auth/login", false, 1, 403},
		{"POST", "/api/v1/auth/login", true, 2, 503},
		{"GET", "/api/v1/mail/mailboxes", true, 1, 403},
		{"GET", "/api/v1/auth-other/login", true, 1, 403},
		{"CONNECT", "/api/v1/auth/login", true, 1, 403},
		{"CONNECT", TunnelPrefix + "smtp", true, 1, 403},
		{"POST", "/api/v1/admin/backup/restore", true, 1, 403},
	} {
		guard := HTTPBackend{Directory: d, Node: n, Frontends: map[string]bool{"frontend": true}, AllowAuthIngress: tc.enabled, Account: func(*http.Request) (string, error) { return AuthIngressAccount, nil }}
		h, err := guard.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(tc.method, "https://backend"+tc.path, nil)
		request.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{Subject: pkix.Name{CommonName: "frontend"}}}}}
		proof := route
		proof.Generation = tc.generation
		SetRouteHeaders(request.Header, proof)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, request)
		if w.Code != tc.want {
			t.Errorf("%s %s: %d want %d", tc.method, tc.path, w.Code, tc.want)
		}
	}
	if err = d.Drain(context.Background(), n.ID, n.Incarnation); err != nil {
		t.Fatal(err)
	}
	if err = d.CheckAuthIngress(context.Background(), route); !errors.Is(err, ErrStale) {
		t.Fatalf("draining auth ingress allowed: %v", err)
	}
	if _, err = d.AuthIngress(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no ready auth ingress: %v", err)
	}
}
