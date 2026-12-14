package smtp

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"mime/quotedprintable"
	"net"
	"net/mail"
	stdsmtp "net/smtp"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gosmtp "github.com/emersion/go-smtp"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/sieve"
	"github.com/tayga/tms/internal/storage"
)

func TestVacationSMTPDelivery(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(dir, "test.db")}})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	tenant, err := store.CreateTenant(ctx, "Office")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.CreateDomain(ctx, tenant.ID, "example.test")
	if err != nil {
		t.Fatal(err)
	}
	create := func(local string) *storage.User {
		t.Helper()
		user, err := store.CreateUser(ctx, &storage.User{DomainID: domain.ID, TenantID: tenant.ID, LocalPart: local,
			Email: local + "@example.test", Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	owner, sender := create("vacation"), create("sender")
	ms := mailstore.New(filepath.Join(dir, "mail"))
	engine := sieve.New(store, ms, slog.Default())
	layer := auth.NewLayer(store, config.LDAPConfig{}, config.MFAConfig{}, config.OIDCConfig{})
	implementation := &backend{store: store, authn: layer, mailstore: ms, sieve: engine, log: slog.Default(), maxSize: 1 << 20}
	server := gosmtp.NewServer(implementation)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	rule, err := store.PutSieveScript(ctx, owner.ID, "keep-test", `require ["fileinto"]; fileinto "Project";`)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SetActiveSieveScript(ctx, owner.ID, rule.Name); err != nil {
		t.Fatal(err)
	}
	send := func(from, subject, extra string) {
		t.Helper()
		raw := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMessage-ID: <%s@example.test>\r\n%s\r\nTest\r\n",
			from, owner.Email, subject, subject, extra)
		if err := stdsmtp.SendMail(listener.Addr().String(), nil, from, []string{owner.Email}, []byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	settings := storage.VacationSettings{State: storage.VacationScheduled, ExternalAudience: storage.VacationAll,
		Start: now.Add(time.Hour), End: now.Add(2 * time.Hour),
		InternalReply: "<html><body>В отпуске.</body></html>", ExternalReply: "Away."}
	save := func() {
		t.Helper()
		if err := store.SaveVacation(ctx, owner.ID, settings); err != nil {
			t.Fatal(err)
		}
	}
	count := func(user *storage.User, name string) []*storage.Message {
		t.Helper()
		box, err := store.GetMailbox(ctx, user.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		msgs, err := store.ListMessages(ctx, box.ID)
		if err != nil {
			t.Fatal(err)
		}
		return msgs
	}
	save()
	send(sender.Email, "too-early", "")
	if _, err := store.GetMailbox(ctx, sender.ID, "INBOX"); err != storage.ErrNotFound {
		t.Fatalf("reply before start or lookup failed: %v", err)
	}
	settings.Start, settings.End = now.Add(-time.Hour), now.Add(time.Hour)
	save()
	send(sender.Email, "suppress", "X-Auto-Response-Suppress: OOF\r\n")
	send(sender.Email, "loop", "Auto-Submitted: auto-replied\r\n")
	send(sender.Email, "list", "List-Id: list.example.test\r\n")
	send(sender.Email, "in-period", "")
	save() // Reopening and saving the same settings must not reset suppression.
	send(sender.Email, "duplicate", "")
	replies := count(sender, "INBOX")
	if len(replies) != 1 {
		t.Fatalf("expected one reply, got %d", len(replies))
	}
	contents, err := ms.Read(replies[0].FilePath)
	if err != nil {
		t.Fatal(err)
	}
	message, err := mail.ReadMessage(strings.NewReader(string(contents)))
	if err != nil {
		t.Fatal(err)
	}
	replyBody, err := io.ReadAll(quotedprintable.NewReader(message.Body))
	if err != nil || string(replyBody) != settings.InternalReply ||
		message.Header.Get("In-Reply-To") != "<in-period@example.test>" ||
		message.Header.Get("Auto-Submitted") != "auto-replied" ||
		!strings.HasPrefix(message.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("unexpected delivered reply %v %q %v", message.Header, replyBody, err)
	}
	send("outside@remote.test", "outside", "")
	jobs, err := store.ClaimOutboundDue(ctx, 10)
	if err != nil || len(jobs) != 1 || jobs[0].EnvelopeFrom != "" || jobs[0].EnvelopeTo != "outside@remote.test" ||
		!strings.Contains(string(jobs[0].Data), "Away.") {
		t.Fatalf("unexpected outbound reply: %v %v", jobs, err)
	}
	settings.Start, settings.End = now.Add(-2*time.Hour), now.Add(-time.Hour)
	save()
	send(sender.Email, "expired", "")
	if got := len(count(sender, "INBOX")); got != 1 {
		t.Fatalf("reply after end, got %d messages", got)
	}
	if got := len(count(owner, "Project")); got != 8 {
		t.Fatalf("the active Sieve rule did not file every original message: %d", got)
	}
}
