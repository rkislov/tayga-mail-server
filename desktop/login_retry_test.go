package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

type loginAttempts struct {
	dials, posts atomic.Int32
}

// Only the dial step is injected. Real net/http, TLS and request tracing
// distinguish a failed connection attempt from a delivered login request.
func loginDialClient(t *testing.T, fail func(int32) error) (*client, *loginAttempts) {
	t.Helper()
	counts := new(loginAttempts)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		counts.posts.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != api+"auth/login" {
			t.Errorf("unexpected login request: %s %s", r.Method, r.URL.Path)
		}
		checkAuthRequest(t, r, map[string]string{"email": "user@example.test", "password": "fixture"})
		io.WriteString(w, `{"tokens":{"access_token":"confirmed"}}`)
	}))
	t.Cleanup(server.Close)
	tr := server.Client().Transport.(*http.Transport).Clone()
	var dialer net.Dialer
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if err := fail(counts.dials.Add(1)); err != nil {
			return nil, &net.OpError{Op: "dial", Net: network, Err: err}
		}
		return dialer.DialContext(ctx, network, addr)
	}
	t.Cleanup(tr.CloseIdleConnections)
	c := newClient(t.Context(), nil, account{Origin: server.URL})
	c.http.Transport = tr
	return c, counts
}

func TestLoginDialTimeoutRecovery(t *testing.T) {
	c, counts := loginDialClient(t, func(attempt int32) error {
		if attempt <= 3 {
			return context.DeadlineExceeded
		}
		return nil
	})
	challenge, err := c.login("user@example.test", "fixture", "", "")
	if err != nil || challenge != "" || c.Tokens.Access != "confirmed" {
		t.Fatalf("login did not recover after %d dials: %v", counts.dials.Load(), err)
	}
	if dials, posts := counts.dials.Load(), counts.posts.Load(); dials != 4 || posts != 1 {
		t.Fatalf("expected 4 dials and 1 POST, got %d and %d", dials, posts)
	}
}

func TestLoginDialBackoffCancellation(t *testing.T) {
	c, counts := loginDialClient(t, func(int32) error { return context.DeadlineExceeded })
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.ctx = ctx
		result := make(chan error, 1)
		go func() {
			_, err := c.login("user@example.test", "fixture", "", "")
			result <- err
		}()
		// Freeze time in the first retry wait. Cancellation must complete the
		// request without advancing the clock to the next scheduled dial.
		synctest.Wait()
		if len(result) != 0 || counts.dials.Load() != 1 {
			t.Fatal("login did not wait for a retry after the first dial timeout")
		}
		cancel()
		synctest.Wait()
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled login: %v", err)
			}
		default:
			t.Fatal("cancellation did not interrupt retry wait")
		}
		if counts.dials.Load() != 1 || counts.posts.Load() != 0 {
			t.Fatalf("unexpected dials or posts on cancellation: %d / %d", counts.dials.Load(), counts.posts.Load())
		}
	})
}

func TestLoginDialPermanentDNS(t *testing.T) {
	dns := &net.DNSError{Name: "missing.example.test", Err: "no such host", IsNotFound: true}
	c, counts := loginDialClient(t, func(int32) error { return dns })
	_, err := c.login("user@example.test", "fixture", "", "")
	if !errors.Is(err, dns) || !errors.Is(err, unavailable) {
		t.Fatalf("expected a DNS error on login, got %v", err)
	}
	if counts.dials.Load() != 1 || counts.posts.Load() != 0 {
		t.Fatalf("permanent DNS failure caused %d dials and %d POSTs", counts.dials.Load(), counts.posts.Load())
	}
}
