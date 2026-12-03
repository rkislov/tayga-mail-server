package mailgateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/mailcluster"
	"io"
	"net"
	"strings"
	"time"
)

func (g *Gateway) ServePOP3(ctx context.Context, ln net.Listener, implicit bool) {
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go g.pop3(ctx, conn, implicit)
	}
}

func (g *Gateway) pop3(ctx context.Context, conn net.Conn, secure bool) {
	defer conn.Close()
	done := make(chan struct{})
	defer close(done)
	go func(original net.Conn) {
		select {
		case <-ctx.Done():
			original.Close()
		case <-done:
		}
	}(conn)
	if secure {
		if g.PublicTLS == nil {
			return
		}
		conn = tls.Server(conn, g.PublicTLS)
	}
	conn.SetDeadline(time.Now().Add(5 * time.Minute))
	reader := bufio.NewReaderSize(conn, 16<<10)
	write := func(format string, args ...any) error { _, err := fmt.Fprintf(conn, format, args...); return err }
	if write("+OK Tayga cluster ready\r\n") != nil {
		return
	}
	username := ""
	for attempt := 0; attempt < 64; attempt++ {
		line, err := reader.ReadSlice('\n')
		if err != nil {
			return
		}
		command, arg, _ := strings.Cut(strings.TrimRight(string(line), "\r\n"), " ")
		command = strings.ToUpper(command)
		arg = strings.TrimSpace(arg)
		switch command {
		case "CAPA":
			_ = write("+OK Capability list\r\nUSER\r\nUIDL\r\nTOP\r\n")
			if !secure && g.PublicTLS != nil {
				_ = write("STLS\r\n")
			}
			_ = write(".\r\n")
		case "QUIT":
			_ = write("+OK Bye\r\n")
			return
		case "NOOP":
			_ = write("+OK\r\n")
		case "STLS":
			if secure || g.PublicTLS == nil || reader.Buffered() != 0 {
				_ = write("-ERR STLS unavailable\r\n")
				continue
			}
			if write("+OK Begin TLS\r\n") != nil {
				return
			}
			tlsConn := tls.Server(conn, g.PublicTLS)
			handshake, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := tlsConn.HandshakeContext(handshake)
			cancel()
			if err != nil {
				return
			}
			conn = tlsConn
			reader = bufio.NewReaderSize(conn, 16<<10)
			secure = true
			username = ""
		case "USER":
			username = arg
			_ = write("+OK Password required\r\n")
		case "PASS":
			if username == "" || !secure && g.PublicTLS != nil {
				_ = write("-ERR Authenticate over TLS\r\n")
				continue
			}
			user, err := g.Auth.Authenticate(ctx, username, arg)
			if err != nil {
				_ = write("-ERR Authentication failed\r\n")
				continue
			}
			route, err := g.Directory.Resolve(ctx, mailcluster.Account(user.ID))
			if err != nil {
				_ = write("-ERR Mailbox owner unavailable\r\n")
				continue
			}
			remote, err := cluster.OpenTunnel(ctx, route, "pop3", g.PrivateTLS, conn.RemoteAddr().String())
			if err != nil {
				_ = write("-ERR Backend unavailable\r\n")
				continue
			}
			remote.SetDeadline(time.Now().Add(20 * time.Second))
			upstream := bufio.NewReaderSize(remote, 16<<10)
			greeting, e := upstream.ReadSlice('\n')
			if e != nil || !strings.HasPrefix(string(greeting), "+OK") {
				remote.Close()
				_ = write("-ERR Backend unavailable\r\n")
				continue
			}
			if strings.ContainsAny(username+arg, "\r\n\x00") {
				remote.Close()
				return
			}
			_, err = fmt.Fprintf(remote, "USER %s\r\n", username)
			if err == nil {
				response, e := upstream.ReadSlice('\n')
				err = e
				if !strings.HasPrefix(string(response), "+OK") {
					err = io.ErrUnexpectedEOF
				}
			}
			if err == nil {
				_, err = fmt.Fprintf(remote, "PASS %s\r\n", arg)
			}
			if err == nil {
				response, e := upstream.ReadSlice('\n')
				err = e
				if !strings.HasPrefix(string(response), "+OK") {
					err = io.ErrUnexpectedEOF
				}
			}
			if err != nil {
				remote.Close()
				_ = write("-ERR Backend authentication unavailable\r\n")
				continue
			}
			if write("+OK Authenticated\r\n") != nil {
				remote.Close()
				return
			}
			conn.SetDeadline(time.Time{})
			remote.SetDeadline(time.Time{})
			cluster.Bridge(ctx, &buffered{Conn: conn, reader: reader}, &buffered{Conn: remote, reader: upstream})
			return
		default:
			_ = write("-ERR Authenticate first\r\n")
		}
	}
}
