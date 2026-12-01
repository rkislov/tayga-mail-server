package httpapi

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestHTTPStartupWithImmediateCancellation(t *testing.T) {
	f := newFileFixture(t)
	cfg := *f.s.cfg
	cfg.Cluster.RuntimeWorkspace = true
	cfg.HTTP.Listen = "127.0.0.1:0"
	cfg.HTTP.TLSListen = ""
	cfg.Mattermost.Enabled = false
	cfg.FlowSync.Enabled = false
	// An already canceled runtime must not construct any listeners.
	for range 16 {
		s := New(&cfg, f.s.log, f.s.store, f.s.authn, f.s.ms, nil, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := s.Start(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal("canceled runtime accepted startup", err)
		}
		if len(s.servers) != 0 {
			t.Fatal("listeners constructed after cancellation")
		}
		stop, done := context.WithTimeout(context.Background(), time.Second)
		for _, server := range s.servers {
			if err := server.Shutdown(stop); err != nil {
				done()
				t.Fatal(err)
			}
		}
		done()
	}
}

func TestHTTPStartupCancellationRace(t *testing.T) {
	f := newFileFixture(t)
	cfg := *f.s.cfg
	cfg.Cluster.RuntimeWorkspace = true
	cfg.HTTP.Listen = "127.0.0.1:0"
	cfg.HTTP.TLSListen = ""
	cfg.Mattermost.Enabled = false
	cfg.FlowSync.Enabled = false
	for range 16 {
		s := New(&cfg, f.s.log, f.s.store, f.s.authn, f.s.ms, nil, nil)
		ctx, cancel := context.WithCancel(context.Background())
		started := make(chan error, 1)
		go func() { started <- s.Start(ctx) }()
		cancel()
		err := <-started
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		stop, done := context.WithTimeout(context.Background(), time.Second)
		for _, server := range s.servers {
			if err := server.Shutdown(stop); err != nil {
				done()
				t.Fatal(err)
			}
		}
		done()
	}
}
