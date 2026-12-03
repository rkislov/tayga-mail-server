package imapserver

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/tlsutil"
)

func TestIMAPSTLSAndStartTLSResyncAfterGap(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.IMAP.Listen = "127.0.0.1:0"
	cfg.IMAP.IMAPS = "127.0.0.1:0"
	cfg.TLS = config.TLSConfig{CertFile: filepath.Join(dir, "cert.pem"), KeyFile: filepath.Join(dir, "key.pem"), CertsDir: filepath.Join(dir, "certs"), AutoGenerate: true}
	st, e := storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(dir, "db")}})
	if e != nil {
		t.Fatal(e)
	}
	defer st.Close()
	tenant, e := st.CreateTenant(ctx, "tls")
	if e != nil {
		t.Fatal(e)
	}
	dom, e := st.CreateDomain(ctx, tenant.ID, "idle.test")
	if e != nil {
		t.Fatal(e)
	}
	hash, e := (auth.Argon2id{}).Hash("password")
	if e != nil {
		t.Fatal(e)
	}
	_, e = st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: dom.ID, Email: "user@idle.test", LocalPart: "user", PasswordHash: hash, AuthSource: "local", Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	manager, e := tlsutil.NewManager(cfg)
	if e != nil {
		t.Fatal(e)
	}
	hub := NewHub(st)
	server := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), st, auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC), mailstore.New(filepath.Join(dir, "mail")), hub, manager, nil)
	if e = server.Start(ctx); e != nil {
		t.Fatal(e)
	}
	defer server.Shutdown(context.Background())
	tlsConfig := &tls.Config{InsecureSkipVerify: true} // local generated fixture certificate
	for i, protocol := range []string{"STARTTLS", "IMAPS"} {
		t.Run(protocol, func(t *testing.T) {
			readLine := func(reader *bufio.Reader) string {
				t.Helper()
				line, e := reader.ReadString('\n')
				if e != nil {
					t.Fatal(e)
				}
				return line
			}
			command := func(conn net.Conn, reader *bufio.Reader, tag, cmd string) {
				t.Helper()
				if _, e := fmt.Fprintf(conn, "%s %s\r\n", tag, cmd); e != nil {
					t.Fatal(e)
				}
				for {
					line := readLine(reader)
					if strings.HasPrefix(line, tag+" ") {
						if !strings.HasPrefix(line, tag+" OK") {
							t.Fatal(line)
						}
						return
					}
				}
			}
			hub.busState(true)
			connect := func() (net.Conn, *bufio.Reader) {
				t.Helper()
				address := server.listeners[i].Addr().String()
				var conn net.Conn
				var e error
				if i == 1 {
					conn, e = tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", address, tlsConfig)
				} else {
					conn, e = net.DialTimeout("tcp", address, 3*time.Second)
				}
				if e != nil {
					t.Fatal(e)
				}
				t.Cleanup(func() { conn.Close() })
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				reader := bufio.NewReader(conn)
				if line := readLine(reader); !strings.HasPrefix(line, "* OK") {
					t.Fatal(line)
				}
				if i == 0 {
					command(conn, reader, "s", "STARTTLS")
					secure := tls.Client(conn, tlsConfig)
					if e = secure.Handshake(); e != nil {
						t.Fatal(e)
					}
					conn = secure
					reader = bufio.NewReader(conn)
				}
				command(conn, reader, "a", "LOGIN user@idle.test password")
				command(conn, reader, "b", "SELECT INBOX")
				return conn, reader
			}
			conn, reader := connect()
			if _, e = fmt.Fprint(conn, "c IDLE\r\n"); e != nil {
				t.Fatal(e)
			}
			if line := readLine(reader); !strings.HasPrefix(line, "+") {
				t.Fatal("IDLE not entered", line)
			}
			hub.busState(false)
			conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, e = reader.ReadString('\n'); e == nil {
				t.Fatal("IDLE survived bus gap")
			}
			if timeout, ok := e.(net.Error); ok && timeout.Timeout() {
				t.Fatal("gap did not interrupt IDLE", e)
			}
			hub.busState(true)
			restored, restoredReader := connect()
			command(restored, restoredReader, "d", "NOOP")
		})
	}
}
