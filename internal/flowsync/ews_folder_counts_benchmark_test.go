package flowsync

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func ewsCountsBenchmarkFixture(b *testing.B, driver string, count int) (context.Context, *ewsHandler, *storage.User) {
	b.Helper()
	ctx := context.Background()
	var st storage.Driver
	var u *storage.User
	var ms *mailstore.Store
	if driver == "sqlite" {
		var eas *easHandler
		ctx, st, u, eas, _, _ = syncFixture(b)
		ms = eas.ms
	} else {
		st, _ = postgresfixture.Open(b)
		tenant, e := st.CreateTenant(ctx, "benchmark")
		if e != nil {
			b.Fatal(e)
		}
		domain, e := st.CreateDomain(ctx, tenant.ID, "ews-bench.test")
		if e != nil {
			b.Fatal(e)
		}
		u, e = st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "user@ews-bench.test", LocalPart: "user", Enabled: true})
		if e != nil {
			b.Fatal(e)
		}
		ms = mailstore.New(filepath.Join(b.TempDir(), "mail"))
	}
	box, e := st.EnsureMailbox(ctx, u.ID, "INBOX", "")
	if e != nil {
		b.Fatal(e)
	}
	if driver == "postgres" {
		_, e = st.DB().ExecContext(ctx, `INSERT INTO messages(id,mailbox_id,uid,size,flags,internal_date,file_path,subject,from_addr,to_addr)
SELECT md5('ews-bench-'||n)::uuid::text,$1,n,10240,
CASE n%4 WHEN 0 THEN '\Seen' WHEN 1 THEN '\Flagged' WHEN 2 THEN '\Seen \Flagged' ELSE '' END,
'2026-12-01T10:00:00Z','missing-benchmark-body','Indexed','sender@ews-bench.test','user@ews-bench.test' FROM generate_series(1,$2)n`, box.ID, count)
		if e != nil {
			b.Fatal(e)
		}
		_, e = st.DB().ExecContext(ctx, `INSERT INTO ews_mail_metadata(message_id,data) SELECT id,'{"importance":2}' FROM messages WHERE mailbox_id=$1 AND uid%10=0;`, box.ID)
		if e != nil {
			b.Fatal(e)
		}
		if _, e = st.DB().ExecContext(ctx, `ANALYZE messages; ANALYZE ews_mail_metadata`); e != nil {
			b.Fatal(e)
		}
	} else {
		tx, e := st.DB().BeginTx(ctx, nil)
		if e != nil {
			b.Fatal(e)
		}
		defer tx.Rollback()
		stmt, e := tx.PrepareContext(ctx, `INSERT INTO messages(id,mailbox_id,uid,size,flags,internal_date,file_path,subject,from_addr,to_addr) VALUES(?,?,?,?,?,?,?,?,?,?)`)
		if e != nil {
			b.Fatal(e)
		}
		for i := 1; i <= count; i++ {
			_, e = stmt.ExecContext(ctx, fmt.Sprintf("bench-%08d", i), box.ID, i, 10240, []string{`\Seen`, `\Flagged`, `\Seen \Flagged`, ""}[i%4], time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), "missing-benchmark-body", "Indexed", "sender@ews-bench.test", u.Email)
			if e != nil {
				stmt.Close()
				b.Fatal(e)
			}
		}
		stmt.Close()
		_, e = tx.ExecContext(ctx, `INSERT INTO ews_mail_metadata(message_id,data) SELECT id,'{"importance":2}' FROM messages WHERE mailbox_id=? AND uid%10=0`, box.ID)
		if e != nil {
			b.Fatal(e)
		}
		if e = tx.Commit(); e != nil {
			b.Fatal(e)
		}
	}
	h := &ewsHandler{store: st, ms: ms}
	xml, e := h.findFolder(ctx, u)
	if e != nil || !strings.Contains(xml, fmt.Sprintf("<t:TotalCount>%d</t:TotalCount>", count)) {
		b.Fatalf("invalid fixture: %v", e)
	}
	return ctx, h, u
}

// Paired binaries use identical fixtures and benchmark code. The baseline
// overlays the EWS handlers and task storage, preserving the previous implementation.
// These are local storage/handler benchmarks, excluding TLS and client latency.
func BenchmarkEWSFolderReads(b *testing.B) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, count := range []int{1000, 20000} {
			for _, kind := range []string{"FindFolder", "NotificationSnapshot"} {
				b.Run(fmt.Sprintf("%s/%d/%s", driver, count, kind), func(b *testing.B) {
					ctx, h, u := ewsCountsBenchmarkFixture(b, driver, count)
					sub := &ewsSubscription{All: true}
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						if kind == "FindFolder" {
							if _, e := h.findFolder(ctx, u); e != nil {
								b.Fatal(e)
							}
						} else {
							got, e := h.notificationSnapshot(ctx, u, sub)
							if e != nil || len(got) < count {
								b.Fatalf("snapshot lost messages: %v", e)
							}
						}
					}
				})
			}
		}
	}
}
