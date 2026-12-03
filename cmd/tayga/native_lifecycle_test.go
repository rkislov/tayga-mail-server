package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	imapserver "github.com/tayga/tms/internal/imap"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/managesieve"
	"github.com/tayga/tms/internal/pop3"
	"github.com/tayga/tms/internal/smtp"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/tlsutil"
)

func TestNativeCancellationDropsIncompleteCommands(t *testing.T) {
	for _, protocol := range []string{"smtp", "pop3", "imap", "sieve"} {
		t.Run(protocol, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cfg, st, layer, ms := nativeFixture(t)
			address := fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			switch protocol {
			case "smtp":
				cfg.SMTP.MX = address
				cfg.SMTP.Submission = ""
				cfg.SMTP.SMTPS = ""
				s := smtp.New(cfg, log, st, layer, ms, nil, nil, nil, nil)
				if e := s.Start(ctx); e != nil {
					t.Fatal(e)
				}
				defer s.Shutdown(context.Background())
			case "pop3":
				cfg.POP3.Listen = address
				cfg.POP3.POP3S = ""
				s := pop3.New(cfg, log, st, layer, ms, nil, nil)
				if e := s.Start(ctx); e != nil {
					t.Fatal(e)
				}
				defer s.Shutdown(context.Background())
			case "imap":
				cfg.IMAP.Listen = address
				cfg.IMAP.IMAPS = ""
				s := imapserver.New(cfg, log, st, layer, ms, nil, nil, nil)
				if e := s.Start(ctx); e != nil {
					t.Fatal(e)
				}
				defer s.Shutdown(context.Background())
			case "sieve":
				cfg.ManageSieve.Listen = address
				s := managesieve.New(cfg, log, st, layer, nil)
				if e := s.Start(ctx); e != nil {
					t.Fatal(e)
				}
				defer s.Shutdown(context.Background())
			}
			c, e := net.DialTimeout("tcp", address, time.Second)
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(5 * time.Second))
			r := bufio.NewReader(c)
			readUntil := func(prefix string) {
				t.Helper()
				for {
					line, e := r.ReadString('\n')
					if e != nil {
						t.Fatal(e)
					}
					if strings.HasPrefix(line, prefix) {
						return
					}
				}
			}
			command := func(text, prefix string) {
				t.Helper()
				if _, e := fmt.Fprint(c, text+"\r\n"); e != nil {
					t.Fatal(e)
				}
				readUntil(prefix)
			}
			switch protocol {
			case "smtp":
				readUntil("220 ")
				command("EHLO client.test", "250 ")
				command("MAIL FROM:<user@lifecycle.test>", "250 ")
				command("RCPT TO:<user@lifecycle.test>", "250 ")
				command("DATA", "354 ")
				fmt.Fprint(c, "Subject: unfinished\r\n\r\npartial")
			case "pop3":
				readUntil("+OK")
				command("USER user@lifecycle.test", "+OK")
				command("PASS password", "+OK")
				command("DELE 1", "+OK")
			case "imap":
				readUntil("* OK")
				command("a LOGIN user@lifecycle.test password", "a OK")
				command("b SELECT INBOX", "b OK")
				command("c IDLE", "+")
			case "sieve":
				readUntil("OK")
				command("AUTHENTICATE \"PLAIN\" \""+base64.StdEncoding.EncodeToString([]byte("\x00user@lifecycle.test\x00password"))+"\"", "OK")
				fmt.Fprint(c, "PUTSCRIPT \"unfinished\" {100+}\r\npartial")
			}
			cancel()
			c.SetReadDeadline(time.Now().Add(time.Second))
			_, e = io.Copy(io.Discard, r)
			if timeout, ok := e.(net.Error); ok && timeout.Timeout() {
				t.Fatal("session survived runtime cancellation", e)
			}
			user, e := st.GetUserByEmail(context.Background(), "user@lifecycle.test")
			if e != nil {
				t.Fatal(e)
			}
			box, e := st.GetMailbox(context.Background(), user.ID, "INBOX")
			if e != nil {
				t.Fatal(e)
			}
			msgs, e := st.ListMessages(context.Background(), box.ID)
			if e != nil || len(msgs) != 1 {
				t.Fatal("cancellation committed partial SMTP/POP3 command", len(msgs), e)
			}
			scripts, e := st.ListSieveScripts(context.Background(), user.ID)
			if e != nil || len(scripts) != 0 {
				t.Fatal("cancellation committed partial script", e)
			}
		})
	}
}
func nativeFixture(t *testing.T) (*config.Config, storage.Driver, *auth.Layer, *mailstore.Store) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.TLS = config.TLSConfig{}
	st, e := storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(dir, "db")}})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { st.Close() })
	tenant, e := st.CreateTenant(ctx, "lifecycle")
	if e != nil {
		t.Fatal(e)
	}
	dom, e := st.CreateDomain(ctx, tenant.ID, "lifecycle.test")
	if e != nil {
		t.Fatal(e)
	}
	layer := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
	hash, e := layer.Hasher.Hash("password")
	if e != nil {
		t.Fatal(e)
	}
	u, e := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: dom.ID, Email: "user@lifecycle.test", LocalPart: "user", PasswordHash: hash, AuthSource: "local", Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	ms := mailstore.New(filepath.Join(dir, "mail"))
	if _, e = ms.EnsureUser(u.Email); e != nil {
		t.Fatal(e)
	}
	box, e := st.EnsureMailbox(ctx, u.ID, "INBOX", ms.UserRoot(u.Email))
	if e != nil {
		t.Fatal(e)
	}
	path, size, e := ms.Deliver(u.Email, "INBOX", []byte("Subject: retained\r\n\r\nbody"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = st.InsertMessage(ctx, &storage.Message{MailboxID: box.ID, Size: size, FilePath: path, InternalDate: time.Now()}); e != nil {
		t.Fatal(e)
	}
	return cfg, st, layer, ms
}
func TestNativeFailedStartupReleasesEarlierListener(t *testing.T) {
	for _, protocol := range []string{"smtp", "pop3", "imap"} {
		t.Run(protocol, func(t *testing.T) {
			cfg, st, layer, ms := nativeFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cert, key, _ := testClusterCertificates(t)("native-lifecycle")
			cfg.TLS = config.TLSConfig{CertFile: cert, KeyFile: key, CertsDir: filepath.Join(t.TempDir(), "certs")}
			manager, e := tlsutil.NewManager(cfg)
			if e != nil {
				t.Fatal(e)
			}
			blocked, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			defer blocked.Close()
			first := fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			var start func(context.Context) error
			switch protocol {
			case "smtp":
				cfg.SMTP.MX = first
				cfg.SMTP.Submission = blocked.Addr().String()
				cfg.SMTP.SMTPS = ""
				start = smtp.New(cfg, log, st, layer, ms, nil, manager, nil, nil).Start
			case "pop3":
				cfg.POP3.Listen = first
				cfg.POP3.POP3S = blocked.Addr().String()
				start = pop3.New(cfg, log, st, layer, ms, manager, nil).Start
			case "imap":
				cfg.IMAP.Listen = first
				cfg.IMAP.IMAPS = blocked.Addr().String()
				start = imapserver.New(cfg, log, st, layer, ms, nil, manager, nil).Start
			}
			if e = start(ctx); e == nil {
				t.Fatal("occupied second port accepted")
			}
			replacement, e := net.Listen("tcp", first)
			if e != nil {
				t.Fatal("partial startup leaked first listener", e)
			}
			replacement.Close()
		})
	}
}

func TestDynamicBackendFailedMailStartupClosesEarlierProtocols(t *testing.T) {
	st, dsn := postgresfixture.Open(t)
	ctx := context.Background()
	directory := &cluster.Directory{DB: st.DB()}
	if e := directory.Init(ctx); e != nil {
		t.Fatal(e)
	}
	cfg := config.Default()
	root := t.TempDir()
	if e := os.WriteFile(filepath.Join(root, ".cluster-volume-id"), []byte("startup-test"), 0600); e != nil {
		t.Fatal(e)
	}
	cfg.Storage = config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: dsn}}
	cfg.Mailstore.Root = filepath.Join(root, "mail")
	cfg.Server.SecretsKey = "startup-test-shared-key"
	cfg.HTTP.Listen = ""
	cfg.HTTP.TLSListen = ""
	cfg.SMTP.MX = ""
	cfg.SMTP.Submission = ""
	cfg.SMTP.SMTPS = ""
	cfg.IMAP.Listen = ""
	cfg.IMAP.IMAPS = ""
	cfg.POP3.Listen = ""
	cfg.POP3.POP3S = ""
	cfg.ManageSieve.Listen = ""
	cert, key, ca := testClusterCertificates(t)("startup-backend")
	base := freePorts(t, 20)
	endpoint := fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
	cfg.Cluster = config.ClusterConfig{Role: "backend", NodeID: "startup-backend", Listen: endpoint, Endpoint: "https://" + endpoint, MailSharding: true, MailPeers: []string{"startup-backend"}, Frontends: []string{"frontend"}, BasePort: base, VolumeID: "startup-test", CertFile: cert, KeyFile: key, CAFile: ca, Capacity: 1}
	cfg.TLS = config.TLSConfig{CertFile: cert, KeyFile: key, CertsDir: filepath.Join(root, "certs")}
	if e := cfg.Validate(); e != nil {
		t.Fatal(e)
	}
	blocked, e := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", base+14))
	if e != nil {
		t.Fatal(e)
	}
	defer blocked.Close()
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if e = runDynamicCluster(runCtx, cfg); e == nil {
		t.Fatal("partial mail runtime marked ready")
	}
	for _, offset := range []int{11, 12, 13} {
		listener, e := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", base+offset))
		if e != nil {
			t.Fatal("constructor failure leaked SMTP listener", offset, e)
		}
		listener.Close()
	}
	nodes, e := directory.Nodes(ctx)
	if e != nil || len(nodes) != 1 || nodes[0].State != "starting" {
		t.Fatal("failed backend advertised readiness", nodes, e)
	}
}

type lifecycleWriteStore struct {
	storage.Driver
	method                     string
	entered, canceled, release chan struct{}
}

func (s *lifecycleWriteStore) wait(ctx context.Context) error {
	close(s.entered)
	select {
	case <-ctx.Done():
		close(s.canceled)
		return ctx.Err()
	case <-s.release:
		return fmt.Errorf("test released blocked write")
	}
}
func (s *lifecycleWriteStore) InsertMessage(ctx context.Context, m *storage.Message) (*storage.Message, error) {
	if s.method == "smtp" {
		return nil, s.wait(ctx)
	}
	return s.Driver.InsertMessage(ctx, m)
}
func (s *lifecycleWriteStore) PutSieveScript(ctx context.Context, user, name, script string) (*storage.SieveScript, error) {
	if s.method == "sieve" {
		return nil, s.wait(ctx)
	}
	return s.Driver.PutSieveScript(ctx, user, name, script)
}
func (s *lifecycleWriteStore) DeleteMessage(ctx context.Context, id string) error {
	if s.method == "pop3" {
		return s.wait(ctx)
	}
	return s.Driver.DeleteMessage(ctx, id)
}
func TestNativeCancellationInterruptsActiveDatabaseWrites(t *testing.T) {
	for _, protocol := range []string{"smtp", "pop3", "sieve"} {
		t.Run(protocol, func(t *testing.T) {
			cfg, st, layer, ms := nativeFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			wrapped := &lifecycleWriteStore{Driver: st, method: protocol, entered: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{})}
			defer close(wrapped.release)
			address := fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1))
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			switch protocol {
			case "smtp":
				cfg.SMTP.MX = address
				cfg.SMTP.Submission = ""
				cfg.SMTP.SMTPS = ""
				s := smtp.New(cfg, logger, wrapped, layer, ms, nil, nil, nil, nil)
				if e := s.Start(ctx); e != nil {
					t.Fatal(e)
				}
				defer s.Shutdown(context.Background())
			case "pop3":
				cfg.POP3.Listen = address
				cfg.POP3.POP3S = ""
				s := pop3.New(cfg, logger, wrapped, layer, ms, nil, nil)
				if e := s.Start(ctx); e != nil {
					t.Fatal(e)
				}
				defer s.Shutdown(context.Background())
			case "sieve":
				cfg.ManageSieve.Listen = address
				s := managesieve.New(cfg, logger, wrapped, layer, nil)
				if e := s.Start(ctx); e != nil {
					t.Fatal(e)
				}
				defer s.Shutdown(context.Background())
			}
			c, e := net.DialTimeout("tcp", address, time.Second)
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(5 * time.Second))
			r := bufio.NewReader(c)
			readUntil := func(prefix string) {
				t.Helper()
				for {
					line, e := r.ReadString('\n')
					if e != nil {
						t.Fatal(e)
					}
					if strings.HasPrefix(line, prefix) {
						return
					}
				}
			}
			command := func(text, prefix string) { t.Helper(); fmt.Fprint(c, text+"\r\n"); readUntil(prefix) }
			switch protocol {
			case "smtp":
				readUntil("220 ")
				command("EHLO client.test", "250 ")
				command("MAIL FROM:<user@lifecycle.test>", "250 ")
				command("RCPT TO:<user@lifecycle.test>", "250 ")
				command("DATA", "354 ")
				fmt.Fprint(c, "Subject: canceled\r\n\r\nbody\r\n.\r\n")
			case "pop3":
				readUntil("+OK")
				command("USER user@lifecycle.test", "+OK")
				command("PASS password", "+OK")
				command("DELE 1", "+OK")
				fmt.Fprint(c, "QUIT\r\n")
			case "sieve":
				readUntil("OK")
				command("AUTHENTICATE \"PLAIN\" \""+base64.StdEncoding.EncodeToString([]byte("\x00user@lifecycle.test\x00password"))+"\"", "OK")
				fmt.Fprint(c, "PUTSCRIPT \"canceled\" {5+}\r\nkeep;\r\n")
			}
			select {
			case <-wrapped.entered:
			case <-time.After(2 * time.Second):
				t.Fatal("database write not reached")
			}
			cancel()
			select {
			case <-wrapped.canceled:
			case <-time.After(time.Second):
				t.Fatal("database write used a detached context")
			}
			user, e := st.GetUserByEmail(context.Background(), "user@lifecycle.test")
			if e != nil {
				t.Fatal(e)
			}
			box, e := st.GetMailbox(context.Background(), user.ID, "INBOX")
			if e != nil {
				t.Fatal(e)
			}
			msgs, e := st.ListMessages(context.Background(), box.ID)
			if e != nil || len(msgs) != 1 {
				t.Fatal("failed write changed mailbox metadata", e, len(msgs))
			}
			if _, e = ms.Read(msgs[0].FilePath); e != nil {
				t.Fatal("canceled POP3 SQL delete removed a retained message", e)
			}
		})
	}
}
