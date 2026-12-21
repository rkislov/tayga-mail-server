// SPDX-License-Identifier: Apache-2.0
package smtp

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	gosmtp "github.com/emersion/go-smtp"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/sieve"
	"github.com/tayga/tms/internal/storage"
)

func TestExternalInviteDelivered(t *testing.T) {
	for _, with := range []bool{false, true} {
		ctx := context.Background()
		dir := t.TempDir()
		check := func(e error) {
			t.Helper()
			if e != nil {
				t.Fatal(e)
			}
		}
		st, e := storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(dir, "check.db")}})
		check(e)
		defer st.Close()
		tenant, e := st.CreateTenant(ctx, "test")
		check(e)
		dom, e := st.CreateDomain(ctx, tenant.ID, "example.com")
		check(e)
		u, e := st.CreateUser(ctx, &storage.User{DomainID: dom.ID, TenantID: tenant.ID, LocalPart: "alice", Email: "alice@example.com", Enabled: true})
		check(e)
		check(st.EnsureDAVDefaults(ctx, u.ID))
		ms := mailstore.New(filepath.Join(dir, "mail"))
		b := &backend{store: st, mailstore: ms, log: slog.Default(), maxSize: 1 << 20}
		if with {
			b.sieve = sieve.New(st, ms, nil)
		}
		for _, fixture := range []string{"external-request.eml", "external-exchange.eml", "external-tnef.eml"} {
			s := &session{backend: b}
			raw, e := os.ReadFile("../calutil/testdata/" + fixture)
			check(e)
			raw = bytes.ReplaceAll(raw, []byte("\n"), []byte("\r\n"))
			check(s.Mail("organizer@outside.example", &gosmtp.MailOptions{}))
			check(s.Rcpt(u.Email, nil))
			check(s.Data(bytes.NewReader(raw)))
		}
		box, e := st.GetMailbox(ctx, u.ID, "INBOX")
		check(e)
		msgs, e := st.ListMessages(ctx, box.ID)
		check(e)
		cal, e := st.GetCalendarByName(ctx, u.ID, "default")
		check(e)
		events, e := st.ListCalendarObjects(ctx, cal.ID)
		check(e)
		invs, e := st.ListCalendarInvitesForUser(ctx, u.ID, false)
		check(e)
		t.Logf("sieve=%v letters=%d events=%d invites=%d", with, len(msgs), len(events), len(invs))
		inbox, e := st.ListCalendarSchedulingInbox(ctx, u.ID)
		check(e)
		if len(msgs) != 3 || len(invs) != 3 || len(events) != 3 || len(inbox) != 3 {
			t.Fatal("expected one message, event, invitation and CalDAV notice per provider")
		}
	}
}
