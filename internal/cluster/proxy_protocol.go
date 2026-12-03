package cluster

import (
	"bufio"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const clientAddressHeader = "X-Tayga-Client-Address"

// Native source addresses are accepted only on loopback listeners behind the
// mTLS ownership-checked tunnel. Public listeners never parse PROXY headers.
func ListenNative(address string, tlsConfig *tls.Config, implicit, proxy bool) (net.Listener, error) {
	if proxy {
		host, _, err := net.SplitHostPort(address)
		if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
			return nil, errors.New("cluster: PROXY protocol listener must bind a literal loopback address")
		}
	}
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	if proxy {
		ln = &proxyListener{Listener: ln}
	}
	if implicit {
		if tlsConfig == nil {
			ln.Close()
			return nil, errors.New("TLS certificate required")
		}
		ln = tls.NewListener(ln, tlsConfig)
	}
	return ln, nil
}

type proxyListener struct{ net.Listener }

func (l *proxyListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &proxyConn{Conn: c, reader: bufio.NewReaderSize(c, 256)}, nil
}

type proxyConn struct {
	net.Conn
	reader *bufio.Reader
	once   sync.Once
	remote net.Addr
	err    error
}

func (c *proxyConn) parse() {
	c.Conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer c.Conn.SetReadDeadline(time.Time{})
	var line []byte
	for len(line) < 108 {
		b, err := c.reader.ReadByte()
		if err != nil {
			c.err = err
			return
		}
		line = append(line, b)
		if b == '\n' {
			break
		}
	}
	if !strings.HasSuffix(string(line), "\r\n") {
		c.err = errors.New("invalid PROXY header")
		return
	}
	parts := strings.Fields(strings.TrimSuffix(string(line), "\r\n"))
	if len(parts) != 6 || parts[0] != "PROXY" || (parts[1] != "TCP4" && parts[1] != "TCP6") {
		c.err = errors.New("invalid PROXY header")
		return
	}
	source, destination := net.ParseIP(parts[2]), net.ParseIP(parts[3])
	port, err := strconv.Atoi(parts[4])
	destPort, destErr := strconv.Atoi(parts[5])
	if err != nil || destErr != nil || port < 1 || port > 65535 || destPort < 1 || destPort > 65535 || source == nil || destination == nil || (parts[1] == "TCP4" && (source.To4() == nil || destination.To4() == nil)) || (parts[1] == "TCP6" && (source.To4() != nil || destination.To4() != nil)) {
		c.err = errors.New("invalid PROXY address")
		return
	}
	c.remote = &net.TCPAddr{IP: source, Port: port}
}

func (c *proxyConn) Read(p []byte) (int, error) {
	c.once.Do(c.parse)
	if c.err != nil {
		return 0, c.err
	}
	return c.reader.Read(p)
}
func (c *proxyConn) RemoteAddr() net.Addr {
	c.once.Do(c.parse)
	if c.remote != nil {
		return c.remote
	}
	return c.Conn.RemoteAddr()
}

func writeProxyHeader(w io.Writer, source, destination string) error {
	host, port, err := net.SplitHostPort(source)
	if err != nil {
		return errors.New("cluster: source TCP address required")
	}
	ip := net.ParseIP(host)
	p, err := strconv.Atoi(port)
	if err != nil || ip == nil || p < 1 || p > 65535 {
		return errors.New("cluster: invalid source TCP address")
	}
	_, destPort, err := net.SplitHostPort(destination)
	if err != nil {
		return err
	}
	family, destIP := "TCP4", "127.0.0.1"
	if ip.To4() == nil {
		family, destIP = "TCP6", "::1"
	}
	_, err = fmt.Fprintf(w, "PROXY %s %s %s %d %s\r\n", family, ip.String(), destIP, p, destPort)
	return err
}
