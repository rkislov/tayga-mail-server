package main

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Simulate a gateway dropping the first connection in the TLS handshake.
type dropFirst struct {
	net.Listener
	count atomic.Int32
}

func (l *dropFirst) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil || l.count.Add(1) != 1 {
			return conn, err
		}
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		_, _ = conn.Read(make([]byte, 8192))
		_ = conn.Close()
	}
}
func TestInterruptedHandshakeRetriesBeforeLogin(t *testing.T) {
	var received atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		checkAuthRequest(t, r, map[string]string{"email": "user@example.test", "password": "fixture"})
		io.WriteString(w, `{"tokens":{"access_token":"test"}}`)
	}))
	l := &dropFirst{Listener: s.Listener}
	s.Listener = l
	s.StartTLS()
	defer s.Close()
	c := newClient(t.Context(), nil, account{Origin: s.URL})
	c.http.Transport = s.Client().Transport
	if _, e := c.login("user@example.test", "fixture", "", ""); e != nil {
		t.Fatal(e)
	}
	if l.count.Load() != 2 || received.Load() != 1 {
		t.Fatal("login must reach server exactly once", l.count.Load(), received.Load())
	}
}

func TestNoRetryAfterPost(t *testing.T) {
	var posted atomic.Int32
	c := testAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Errorf("method %s", r.Method)
		}
		posted.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		conn, _, e := w.(http.Hijacker).Hijack()
		if e != nil {
			t.Error(e)
			return
		}
		_ = conn.Close()
	}))
	_, err := c.login("user@example.test", "fixture", "", "")
	if !errors.Is(err, unavailable) || posted.Load() != 1 {
		t.Fatal("ambiguous request was repeated", posted.Load(), err)
	}
}
func TestCheckServerDoesNotSendCredentials(t *testing.T) {
	for _, code := range []int{401, 200, 404, 503} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/api/v1/me" || r.ContentLength != 0 || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Error("unexpected probe content")
			}
			w.WriteHeader(code)
		}))
		err := probeServer(t.Context(), s.URL)
		s.Close()
		if (err == nil) != (code == 401) {
			t.Errorf("response %d, probe %v", code, err)
		}
	}
}
func TestServerFailureMessages(t *testing.T) {
	for _, v := range []struct {
		cause error
		want  string
	}{
		{io.EOF, "до отправки"}, {context.DeadlineExceeded, "время"}, {&net.DNSError{Name: "secret.test"}, "DNS"},
		{x509.UnknownAuthorityError{}, "не доверяет"}, {x509.HostnameError{Host: "secret.test"}, "другого адреса"},
	} {
		got := connectionFailure(v.cause, true)
		if !errors.Is(got, unavailable) || !strings.Contains(got.Error(), v.want) || strings.Contains(got.Error(), "secret.test") {
			t.Error(got)
		}
	}
}
func TestCancelWhileWaitingForRefresh(t *testing.T) {
	c := newClient(t.Context(), nil, account{})
	c.refreshing <- struct{}{}
	ctx, cancel := context.WithTimeout(c.ctx, 25*time.Millisecond)
	defer cancel()
	if _, err := c.refresh(ctx, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled refresh returned %v", err)
	}
}
func TestServerProbe(t *testing.T) {
	host := os.Getenv("TAYGA_DESKTOP_PROBE_SERVER")
	if host == "" {
		t.Skip("requires explicit server address")
	}
	if err := probeServer(t.Context(), host); err != nil {
		t.Fatal(err)
	}
}
