package tlsutil

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"
)

func TestHTTP3AlongsideHTTPS(t *testing.T) {
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	pool := x509.NewCertPool()
	pool.AddCert(fixture.Certificate())
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprintf("udpBusy=%v", busy), func(t *testing.T) {
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, r.ProtoMajor)
			}))
			s.EnableHTTP2 = true
			s.Config.TLSConfig = fixture.TLS.Clone()
			s.Config.TLSConfig.NextProtos = []string{"h2", "http/1.1"}
			addr := s.Listener.Addr()
			if busy {
				other, err := net.ListenPacket("udp", addr.String())
				if err != nil {
					t.Fatal(err)
				}
				defer other.Close()
			}
			stop := EnableHTTP3(s.Config, addr, slog.Default())
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				stop(ctx)
			}()
			s.StartTLS()
			defer s.Close()
			alt := ""
			if !busy {
				alt = fmt.Sprintf(`h3=":%d"; ma=3600`, addr.(*net.TCPAddr).Port)
			}
			check := func(client *http.Client, proto int) {
				t.Helper()
				client.Timeout = 5 * time.Second
				res, err := client.Get(s.URL + "/healthz")
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				body, err := io.ReadAll(res.Body)
				if err != nil || res.ProtoMajor != proto || string(body) != fmt.Sprint(proto) || res.Header.Get("Alt-Svc") != alt {
					t.Fatalf("got %s, %q, %v, %v", res.Proto, body, res.Header, err)
				}
			}
			check(s.Client(), 2)
			if !busy {
				tr := &http3.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
				defer tr.Close()
				check(&http.Client{Transport: tr}, 3)
			}
		})
	}
}
