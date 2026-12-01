package httpapi

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/tlsutil"
)

func TestHTTPFailedStartupReleasesEarlierListener(t *testing.T) {
	f := newFileFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	blocked, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer blocked.Close()
	reservation, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	first := reservation.Addr().String()
	reservation.Close()
	dir := t.TempDir()
	f.s.cfg.TLS = config.TLSConfig{CertFile: filepath.Join(dir, "cert"), KeyFile: filepath.Join(dir, "key"), CertsDir: filepath.Join(dir, "certs"), AutoGenerate: true}
	f.s.tls, e = tlsutil.NewManager(f.s.cfg)
	if e != nil {
		t.Fatal(e)
	}
	f.s.cfg.Cluster.RuntimeWorkspace = true
	f.s.cfg.HTTP.TLSListen = first
	f.s.cfg.HTTP.Listen = blocked.Addr().String()
	if e = f.s.Start(ctx); e == nil {
		t.Fatal("occupied HTTP port accepted")
	}
	replacement, e := net.Listen("tcp", first)
	if e != nil {
		t.Fatal("partial HTTP startup leaked HTTPS listener", e)
	}
	replacement.Close()
}

type lifecyclePingStore struct {
	storage.Driver
	entered  chan struct{}
	canceled chan struct{}
}

func (s *lifecyclePingStore) Ping(ctx context.Context) error {
	close(s.entered)
	<-ctx.Done()
	close(s.canceled)
	return ctx.Err()
}
func TestHTTPRequestsInheritRuntimeCancellation(t *testing.T) {
	f := newFileFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reservation, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	address := reservation.Addr().String()
	reservation.Close()
	wrapped := &lifecyclePingStore{Driver: f.s.store, entered: make(chan struct{}), canceled: make(chan struct{})}
	f.s.store = wrapped
	f.s.cfg.Cluster.RuntimeWorkspace = true
	f.s.cfg.HTTP.Listen = address
	f.s.cfg.HTTP.TLSListen = ""
	if e = f.s.Start(ctx); e != nil {
		t.Fatal(e)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	done := make(chan struct{})
	go func() {
		defer close(done)
		response, e := client.Get("http://" + address + "/readyz")
		if e == nil {
			response.Body.Close()
		}
	}()
	select {
	case <-wrapped.entered:
	case <-time.After(time.Second):
		t.Fatal("request not started")
	}
	cancel()
	select {
	case <-wrapped.canceled:
	case <-time.After(time.Second):
		t.Fatal("request SQL context survived runtime cancellation")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("HTTP request survived cancellation")
	}
}
