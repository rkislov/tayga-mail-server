package cluster

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const TunnelPrefix = "/__cluster/tunnel/"

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }
func (c *bufferedConn) CloseWrite() error {
	if c, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return c.CloseWrite()
	}
	return c.Conn.Close()
}

// OpenTunnel encapsulates a native protocol stream in authenticated cluster
// TLS. STARTTLS and implicit TLS bytes pass unchanged to the owning backend.
func OpenTunnel(ctx context.Context, route Route, protocol string, config *tls.Config, clientAddress ...string) (net.Conn, error) {
	if protocol == "" || config == nil || config.InsecureSkipVerify {
		return nil, errors.New("cluster: verified TLS and protocol required")
	}
	target, err := url.Parse(route.URL)
	if err != nil || target.Scheme != "https" {
		return nil, ErrUnavailable
	}
	address := target.Host
	if target.Port() == "" {
		address = net.JoinHostPort(target.Hostname(), "443")
	}
	tlsConfig := config.Clone()
	tlsConfig.ServerName = target.Hostname()
	dialer := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: tlsConfig}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			conn.Close()
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	if d, yes := ctx.Deadline(); yes && d.Before(deadline) {
		deadline = d
	}
	conn.SetDeadline(deadline)
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Path: TunnelPrefix + protocol}, Host: target.Host, Header: make(http.Header)}
	req.Header.Set(headerAccount, route.Account)
	req.Header.Set(headerNode, route.NodeID)
	req.Header.Set(headerIncarnation, route.Incarnation)
	req.Header.Set(headerGeneration, strconv.FormatInt(route.Generation, 10))
	if len(clientAddress) > 0 {
		req.Header.Set(clientAddressHeader, clientAddress[0])
	}
	if err = req.Write(conn); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("cluster: tunnel rejected (%d)", resp.StatusCode)
	}
	conn.SetDeadline(time.Time{})
	ok = true
	return &bufferedConn{Conn: conn, reader: reader}, nil
}

// Bridge preserves half-close semantics and closes hijacked connections on
// shutdown. http.Server.Shutdown alone does not close CONNECT/WebSocket streams.
func Bridge(ctx context.Context, a, b net.Conn) {
	defer a.Close()
	defer b.Close()
	done := make(chan struct{}, 2)
	pump := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)
		if err != nil {
			a.Close()
			b.Close()
		} else if c, ok := dst.(interface{ CloseWrite() error }); ok {
			c.CloseWrite()
		} else {
			dst.Close()
		}
		done <- struct{}{}
	}
	go pump(a, b)
	go pump(b, a)
	for remaining := 2; remaining > 0; remaining-- {
		select {
		case <-ctx.Done():
			a.Close()
			b.Close()
			<-done
		case <-done:
		}
	}
}

// TunnelHandler permits only provisioned loopback targets. A verified backend
// ownership/mTLS guard must wrap this handler before it is exposed.
func TunnelHandler(ctx context.Context, targets map[string]string, ready func(context.Context) error, proxyHeader ...bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protocol := strings.TrimPrefix(r.URL.Path, TunnelPrefix)
		address, ok := targets[protocol]
		if !strings.HasPrefix(r.URL.Path, TunnelPrefix) || r.Method != http.MethodConnect || !ok {
			http.Error(w, "unknown protocol", 404)
			return
		}
		host, _, err := net.SplitHostPort(address)
		if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
			http.Error(w, "invalid internal target", 503)
			return
		}
		if _, ok := RequestRoute(r.Context()); !ok {
			http.Error(w, "verified cluster route required", 403)
			return
		}
		if err = ready(r.Context()); err != nil {
			http.Error(w, "service unavailable", 503)
			return
		}
		conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(r.Context(), "tcp", address)
		if err != nil {
			http.Error(w, "service unavailable", 503)
			return
		}
		if len(proxyHeader) > 0 && proxyHeader[0] {
			if err = writeProxyHeader(conn, r.Header.Get(clientAddressHeader), conn.RemoteAddr().String()); err != nil {
				conn.Close()
				http.Error(w, "client address unavailable", 503)
				return
			}
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			conn.Close()
			http.Error(w, "tunnel unsupported", 500)
			return
		}
		client, rw, err := hijacker.Hijack()
		if err != nil {
			conn.Close()
			return
		}
		if _, err = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err == nil {
			err = rw.Flush()
		}
		if err != nil {
			client.Close()
			conn.Close()
			return
		}
		Bridge(ctx, &bufferedConn{Conn: client, reader: rw.Reader}, conn)
	})
}

func ServeTCP(ctx context.Context, listener net.Listener, directory *Directory, config *tls.Config, account, protocol string) {
	ServeTCPResolved(ctx, listener, config, protocol, func(ctx context.Context) (Route, error) { return directory.Resolve(ctx, account) })
}

// ServeTCPResolved chooses a destination before any application bytes flow.
// An established session is never retried or replayed against another node.
func ServeTCPResolved(ctx context.Context, listener net.Listener, config *tls.Config, protocol string, resolve func(context.Context) (Route, error)) {
	go func() { <-ctx.Done(); listener.Close() }()
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			connectCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			route, err := resolve(connectCtx)
			if err != nil {
				return
			}
			upstream, err := OpenTunnel(connectCtx, route, protocol, config, conn.RemoteAddr().String())
			if err != nil {
				return
			}
			Bridge(ctx, conn, upstream)
		}()
	}
}
