// Package mailgateway authenticates frontend sessions before selecting the
// owning backend, then hands over the complete native protocol stream.
package mailgateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-sasl"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/mailcluster"
	"github.com/tayga/tms/internal/storage"
)

type Gateway struct {
	Auth       *auth.Layer
	Directory  *cluster.Directory
	PrivateTLS *tls.Config
	PublicTLS  *tls.Config
}

type buffered struct {
	net.Conn
	reader *bufio.Reader
}

func (c *buffered) Read(p []byte) (int, error) { return c.reader.Read(p) }
func (c *buffered) CloseWrite() error {
	if c, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return c.CloseWrite()
	}
	return c.Conn.Close()
}

func (g *Gateway) ServeIMAP(ctx context.Context, ln net.Listener, implicit bool) {
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go g.imap(ctx, conn, implicit)
	}
}

func validTag(tag string) bool {
	if tag == "" || len(tag) > 64 {
		return false
	}
	for _, ch := range tag {
		if ch < 33 || ch > 126 || strings.ContainsRune("(){}%*\"\\[]+", ch) {
			return false
		}
	}
	return true
}

func (g *Gateway) imap(ctx context.Context, conn net.Conn, secure bool) {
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
	conn.SetDeadline(time.Now().Add(5 * time.Minute))
	if secure {
		if g.PublicTLS == nil {
			return
		}
		conn = tls.Server(conn, g.PublicTLS)
		secure = true
	}
	var writeMu sync.Mutex
	write := func(format string, args ...any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_, err := fmt.Fprintf(conn, format, args...)
		return err
	}
	capabilities := func() string {
		if !secure && g.PublicTLS != nil {
			return "IMAP4rev1 STARTTLS LOGINDISABLED LITERAL+"
		}
		caps := "IMAP4rev1 AUTH=PLAIN AUTH=XOAUTH2 AUTH=OAUTHBEARER SASL-IR LITERAL+"
		if secure && g.Auth.HasKerberos() {
			caps += " AUTH=GSSAPI"
		}
		return caps
	}
	if write("* OK [CAPABILITY %s] Tayga cluster ready\r\n", capabilities()) != nil {
		return
	}
	limit := &io.LimitedReader{R: conn, N: 32 << 10}
	reader := bufio.NewReaderSize(limit, 32<<10)
	continues := make(chan bool)
	go func() {
		for {
			select {
			case <-done:
				return
			case <-continues:
				_ = write("+ Ready for literal\r\n")
			}
		}
	}()
	parser := imap.NewServerReader(reader, continues)
	parser.MaxLiteralSize = 16 << 10
	for attempt := 0; attempt < 64; attempt++ {
		limit.N = 32 << 10
		fields, err := parser.ReadLine()
		if err != nil {
			return
		}
		var command imap.Command
		if command.Parse(fields) != nil || !validTag(command.Tag) {
			return
		}
		tag := command.Tag
		switch command.Name {
		case "CAPABILITY":
			_ = write("* CAPABILITY %s\r\n%s OK CAPABILITY completed\r\n", capabilities(), tag)
			continue
		case "NOOP":
			_ = write("%s OK NOOP completed\r\n", tag)
			continue
		case "ID":
			_ = write("* ID NIL\r\n%s OK ID completed\r\n", tag)
			continue
		case "LOGOUT":
			_ = write("* BYE Logging out\r\n%s OK LOGOUT completed\r\n", tag)
			return
		case "STARTTLS":
			if secure || g.PublicTLS == nil || len(command.Arguments) != 0 {
				_ = write("%s BAD STARTTLS unavailable\r\n", tag)
				continue
			}
			if reader.Buffered() != 0 {
				return
			}
			if write("%s OK Begin TLS\r\n", tag) != nil {
				return
			}
			writeMu.Lock()
			tlsConn := tls.Server(conn, g.PublicTLS)
			conn = tlsConn
			writeMu.Unlock()
			handshake, stop := context.WithTimeout(ctx, 10*time.Second)
			err = tlsConn.HandshakeContext(handshake)
			stop()
			if err != nil {
				return
			}
			secure = true
			limit = &io.LimitedReader{R: conn, N: 32 << 10}
			reader = bufio.NewReaderSize(limit, 32<<10)
			parser = imap.NewServerReader(reader, continues)
			parser.MaxLiteralSize = 16 << 10
			continue
		case "LOGIN", "AUTHENTICATE":
		default:
			_ = write("%s BAD Authenticate first\r\n", tag)
			continue
		}
		if !secure && g.PublicTLS != nil {
			_ = write("%s NO [PRIVACYREQUIRED] TLS required\r\n", tag)
			continue
		}
		var user *storage.User
		mechanism := "PLAIN"
		var payload []byte
		if command.Name == "LOGIN" {
			if len(command.Arguments) != 2 {
				_ = write("%s BAD LOGIN arguments\r\n", tag)
				continue
			}
			username, e1 := imap.ParseString(command.Arguments[0])
			password, e2 := imap.ParseString(command.Arguments[1])
			if e1 != nil || e2 != nil {
				_ = write("%s BAD LOGIN arguments\r\n", tag)
				continue
			}
			user, err = g.Auth.Authenticate(ctx, username, password)
			payload = []byte("\x00" + username + "\x00" + password)
		} else {
			if len(command.Arguments) < 1 || len(command.Arguments) > 2 {
				_ = write("%s BAD AUTHENTICATE arguments\r\n", tag)
				continue
			}
			mechanism, err = imap.ParseString(command.Arguments[0])
			mechanism = strings.ToUpper(mechanism)
			if err != nil {
				return
			}
			var server sasl.Server
			switch mechanism {
			case "GSSAPI":
				if !secure || !g.Auth.HasKerberos() {
					_ = write("%s NO GSSAPI unavailable\r\n", tag)
					continue
				}
				server = g.Auth.NewGSSAPI("imap", true, func(u *storage.User) error { user = u; return nil })
			case "PLAIN":
				server = sasl.NewPlainServer(func(identity, username, password string) error {
					if identity != "" && identity != username {
						return errors.New("authorization identity mismatch")
					}
					var err error
					user, err = g.Auth.Authenticate(ctx, username, password)
					return err
				})
			case auth.XOAuth2:
				server = auth.NewXOAuth2Server(func(username, token string) error {
					var err error
					user, err = g.Auth.AuthenticateToken(ctx, username, token)
					return err
				})
			case sasl.OAuthBearer:
				server = sasl.NewOAuthBearerServer(func(options sasl.OAuthBearerOptions) *sasl.OAuthBearerError {
					var err error
					user, err = g.Auth.AuthenticateToken(ctx, options.Username, options.Token)
					if err != nil {
						return &sasl.OAuthBearerError{Status: "invalid_token", Schemes: "bearer"}
					}
					return nil
				})
			default:
				_ = write("%s NO Unsupported authentication mechanism\r\n", tag)
				continue
			}
			var response []byte
			if len(command.Arguments) == 2 {
				encoded, e := imap.ParseString(command.Arguments[1])
				if e != nil {
					return
				}
				if encoded == "=" {
					response = []byte{}
				} else {
					response, err = base64.StdEncoding.DecodeString(encoded)
					if err != nil {
						return
					}
				}
			}
			err = nil
			for round := 0; round < 4; round++ {
				payload = append([]byte(nil), response...)
				challenge, finished, e := server.Next(response)
				if e != nil {
					err = e
					break
				}
				if finished {
					break
				}
				if write("+ %s\r\n", base64.StdEncoding.EncodeToString(challenge)) != nil {
					return
				}
				line, e := reader.ReadString('\n')
				if e != nil {
					return
				}
				line = strings.TrimSpace(line)
				if line == "*" {
					err = errors.New("cancelled")
					break
				}
				response, err = base64.StdEncoding.DecodeString(line)
				if err != nil {
					break
				}
			}
		}
		if err != nil || user == nil {
			_ = write("%s NO [AUTHENTICATIONFAILED] Authentication failed\r\n", tag)
			continue
		}
		route, err := g.Directory.Resolve(ctx, mailcluster.Account(user.ID))
		if err != nil {
			_ = write("%s NO [UNAVAILABLE] Mailbox owner unavailable\r\n", tag)
			continue
		}
		upstream, err := cluster.OpenTunnel(ctx, route, "imap", g.PrivateTLS, conn.RemoteAddr().String())
		if err != nil {
			_ = write("%s NO [UNAVAILABLE] Mailbox backend unavailable\r\n", tag)
			continue
		}
		// A Kerberos AP-REQ can only be accepted once. Forward an opaque
		// IMAP-only, one-use assertion across the authenticated cluster tunnel.
		if mechanism == "GSSAPI" {
			payload, err = g.Auth.IMAPHandoff(ctx, user)
			if err != nil {
				upstream.Close()
				_ = write("%s NO [UNAVAILABLE] Backend authorization unavailable\r\n", tag)
				continue
			}
			mechanism = auth.IMAPClusterMechanism
		}
		remote := bufio.NewReaderSize(upstream, 32<<10)
		upstream.SetDeadline(time.Now().Add(20 * time.Second))
		line, err := remote.ReadString('\n')
		if err == nil && strings.HasPrefix(line, "* OK") {
			_, err = fmt.Fprintf(upstream, "%s AUTHENTICATE %s %s\r\n", tag, mechanism, base64.StdEncoding.EncodeToString(payload))
		} else {
			err = errors.New("backend greeting unavailable")
		}
		accepted := false
		for round := 0; err == nil && round < 5; round++ {
			line, err = remote.ReadString('\n')
			if err != nil {
				break
			}
			if strings.HasPrefix(line, "+") {
				_, err = io.WriteString(upstream, "\r\n")
				continue
			}
			if strings.HasPrefix(line, tag+" ") {
				accepted = strings.HasPrefix(strings.ToUpper(line), strings.ToUpper(tag)+" OK")
				break
			}
		}
		if !accepted || err != nil {
			upstream.Close()
			_ = write("%s NO [UNAVAILABLE] Backend authentication unavailable\r\n", tag)
			continue
		}
		if write("%s OK AUTHENTICATE completed\r\n", tag) != nil {
			upstream.Close()
			return
		}
		limit.N = math.MaxInt64
		conn.SetDeadline(time.Time{})
		upstream.SetDeadline(time.Time{})
		cluster.Bridge(ctx, &buffered{Conn: conn, reader: reader}, &buffered{Conn: upstream, reader: remote})
		return
	}
}
