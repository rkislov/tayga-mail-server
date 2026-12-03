package cluster

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNativeTunnelPreservesBufferedBytesAndHalfClose(t *testing.T) {
	d := testDirectory(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	local, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	go func() {
		conn, err := local.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.Write([]byte("greeting\r\n"))
		body, _ := io.ReadAll(conn)
		conn.Write(body)
	}()
	serverTLS, clientTLS := clusterTLS(t)
	backend := httptest.NewUnstartedServer(nil)
	backend.TLS = serverTLS
	backend.StartTLS()
	defer backend.Close()
	n := Node{ID: "backend", Incarnation: uuid.NewString(), URL: backend.URL, Capacity: 1}
	if err = d.Register(ctx, n); err != nil {
		t.Fatal(err)
	}
	guard := HTTPBackend{Directory: d, Node: n, Frontends: map[string]bool{"frontend": true}, Account: func(*http.Request) (string, error) { return "workspace", nil }}
	h, err := guard.Handler(TunnelHandler(ctx, map[string]string{"imap": local.Addr().String()}, func(context.Context) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	backend.Config.Handler = h
	route, err := d.Resolve(ctx, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := OpenTunnel(ctx, route, "imap", clientTLS)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	conn.Write([]byte("client payload\r\n"))
	if err = conn.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "greeting\r\nclient payload\r\n" {
		t.Fatalf("corrupted tunnel bytes: %q", body)
	}
}
