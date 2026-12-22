package tlsutil

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// EnableHTTP3 attaches QUIC to a public HTTPS listener before ServeTLS runs.
// Use the actual TCP address, including an OS-assigned port, and retain the
// existing handler, certificate rotation and client certificate policy.
func EnableHTTP3(s *http.Server, addr net.Addr, log *slog.Logger) func(context.Context) {
	skip := func(context.Context) {}
	if s.TLSConfig == nil || s.Handler == nil {
		return skip
	}
	ln, err := quic.ListenAddr(addr.String(), http3.ConfigureTLSConfig(s.TLSConfig), &quic.Config{
		Allow0RTT: false, HandshakeIdleTimeout: 5 * time.Second,
	})
	if err != nil {
		log.Warn("HTTP/3 unavailable, continuing over TCP", "addr", addr.String(), "err", err)
		return skip
	}
	handler := s.Handler
	alt := fmt.Sprintf(`h3=":%d"; ma=3600`, ln.Addr().(*net.UDPAddr).Port)
	var active atomic.Bool
	active.Store(true)
	s.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if active.Load() {
			w.Header().Set("Alt-Svc", alt)
		}
		handler.ServeHTTP(w, r)
	})
	h3 := &http3.Server{Handler: s.Handler, MaxHeaderBytes: s.MaxHeaderBytes, IdleTimeout: 90 * time.Second, Logger: log}
	log.Info("https listening over HTTP/3", "addr", ln.Addr().String())
	go func() {
		if err := h3.ServeListener(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			active.Store(false)
			log.Error("HTTP/3 serve stopped", "err", err)
		}
	}()
	return func(ctx context.Context) {
		active.Store(false)
		_ = h3.Shutdown(ctx)
		_ = ln.Close()
	}
}
