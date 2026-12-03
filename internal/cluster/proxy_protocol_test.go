package cluster

import (
	"bufio"
	"crypto/tls"
	"net"
	"strings"
	"testing"
	"time"
)

func TestProxyProtocolBeforeNativeTLS(t *testing.T) {
	for _, secure := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "implicit-tls"}[secure], func(t *testing.T) {
			serverTLS, clientTLS := clusterTLS(t)
			serverTLS.ClientAuth = tls.NoClientCert
			listener, err := ListenNative("127.0.0.1:0", serverTLS, secure, true)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			completed := make(chan error, 1)
			go func() {
				c, err := listener.Accept()
				if err != nil {
					completed <- err
					return
				}
				defer c.Close()
				c.SetDeadline(time.Now().Add(3 * time.Second))
				_, err = c.Write([]byte(c.RemoteAddr().String() + "\r\n"))
				completed <- err
			}()
			conn, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			if err = writeProxyHeader(conn, "203.0.113.7:34567", listener.Addr().String()); err != nil {
				t.Fatal(err)
			}
			if secure {
				c := clientTLS.Clone()
				c.ServerName = "127.0.0.1"
				conn = tls.Client(conn, c)
			}
			line, err := bufio.NewReader(conn).ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if line != "203.0.113.7:34567\r\n" {
				t.Fatalf("lost client identity: %q", line)
			}
			if err = <-completed; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProxyProtocolRejectsMalformedOrUntrustedInputs(t *testing.T) {
	if ln, err := ListenNative("0.0.0.0:0", nil, false, true); err == nil {
		ln.Close()
		t.Fatal("public PROXY listener allowed")
	}
	for _, line := range []string{"EHLO example.test\r\n", "PROXY TCP4 1.2.3.4 127.0.0.1 -1 25\r\n", "PROXY TCP6 1.2.3.4 ::1 5 25\r\n", strings.Repeat("x", 109)} {
		a, b := net.Pipe()
		go func() { defer b.Close(); b.Write([]byte(line)) }()
		c := &proxyConn{Conn: a, reader: bufio.NewReader(a)}
		if _, err := c.Read(make([]byte, 1)); err == nil {
			t.Fatalf("malformed source header accepted: %q", line)
		}
		a.Close()
	}
}
