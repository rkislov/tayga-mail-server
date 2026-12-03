package storage_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestMailReportsSQLite(t *testing.T) {
	st, e := storage.Open(context.Background(), config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "db")}})
	if e != nil {
		t.Fatal(e)
	}
	defer st.Close()
	exerciseMailReports(t, st, false)
}
func TestMailReportsPostgres(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	exerciseMailReports(t, st, true)
}
func exerciseMailReports(t *testing.T, st storage.Driver, pg bool) {
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := st.AppendMailReportEvent(ctx, "tlsrpt", "report.test", `{"ResultType":"successful-session"}`, 1); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if _, e := st.ClaimMailReport(ctx, "tlsrpt"); e != storage.ErrNotFound {
		t.Fatal("current UTC day sealed prematurely", e)
	}
	if _, e := st.DB().Exec(`UPDATE mail_report_events SET day='2000-01-01'`); e != nil {
		t.Fatal(e)
	}
	claims := make(chan *storage.MailReportJob, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			job, e := st.ClaimMailReport(ctx, "tlsrpt")
			if e != nil && e != storage.ErrNotFound {
				t.Error(e)
			}
			claims <- job
		}()
	}
	wg.Wait()
	close(claims)
	var original *storage.MailReportJob
	count := 0
	for job := range claims {
		if job != nil {
			count++
			original = job
		}
	}
	if count != 1 || len(original.Events) != 1 || original.Events[0].Count != 32 {
		t.Fatal("snapshot/counts", count, original)
	}
	if e := st.AppendMailReportEvent(ctx, "tlsrpt", "report.test", `{"ResultType":"successful-session"}`, 2); e != nil {
		t.Fatal(e)
	}
	if _, e := st.DB().Exec(`UPDATE mail_report_jobs SET lease_until=0`); e != nil {
		t.Fatal(e)
	}
	if e := st.CommitMailReport(ctx, original, "sender@report.test", nil, nil); !errors.Is(e, storage.ErrJobLease) {
		t.Fatal("expired report committed", e)
	}
	current, e := st.ClaimMailReport(ctx, "tlsrpt")
	if e != nil {
		t.Fatal(e)
	}
	if current.ID != original.ID || current.LeaseToken == original.LeaseToken || current.Events[0].Count != 32 {
		t.Fatal("snapshot changed on recovery", current)
	}
	if e = st.CommitMailReport(ctx, original, "sender@report.test", []string{"a@example.net"}, []byte("stale")); !errors.Is(e, storage.ErrJobLease) {
		t.Fatal("stale reporter committed", e)
	}
	fault := `CREATE TRIGGER reject_mail_report BEFORE INSERT ON outbound_queue WHEN NEW.envelope_to='reject@example.net' BEGIN SELECT RAISE(ABORT,'test fault'); END`
	if pg {
		fault = `ALTER TABLE outbound_queue ADD CONSTRAINT reject_mail_report CHECK(envelope_to<>'reject@example.net')`
	}
	if _, e = st.DB().Exec(fault); e != nil {
		t.Fatal(e)
	}
	if e = st.CommitMailReport(ctx, current, "sender@report.test", []string{"a@example.net", "reject@example.net"}, []byte("report")); e == nil {
		t.Fatal("report insertion fault ignored")
	}
	if n, e := st.CountOutbound(ctx); e != nil || n != 0 {
		t.Fatal("partial recipient handoff", n, e)
	}
	drop := `DROP TRIGGER reject_mail_report`
	if pg {
		drop = `ALTER TABLE outbound_queue DROP CONSTRAINT reject_mail_report`
	}
	if _, e = st.DB().Exec(drop); e != nil {
		t.Fatal(e)
	}
	if e = st.CommitMailReport(ctx, current, "sender@report.test", []string{"a@example.net", "b@example.net", "A@example.net"}, []byte("report")); e != nil {
		t.Fatal(e)
	}
	if n, e := st.CountOutbound(ctx); e != nil || n != 2 {
		t.Fatal("report handoff", n, e)
	}
	if e = st.CommitMailReport(ctx, current, "sender@report.test", []string{"a@example.net"}, []byte("report")); !errors.Is(e, storage.ErrJobLease) {
		t.Fatal("report replayed", e)
	}
	var remaining int64
	if e = st.DB().QueryRow(`SELECT SUM(count) FROM mail_report_events`).Scan(&remaining); e != nil || remaining != 2 {
		t.Fatal("new events disappeared with old report", remaining, e)
	}
	legacy := &storage.DMARCAggRow{Domain: "legacy.test", Day: "2000-01-02", Count: 7, RUA: "mailto:a@example.net,mailto:b@example.net", SourceIP: "192.0.2.1"}
	if e = st.UpsertDMARCAgg(ctx, legacy); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		if e = st.ImportLegacyMailReports(ctx); e != nil {
			t.Fatal(e)
		}
	}
	restored, e := st.ClaimMailReport(ctx, "dmarc")
	if e != nil || len(restored.Events) != 1 || restored.Events[0].Count != 7 {
		t.Fatal("legacy report migration", restored, e)
	}
	if e = st.CommitMailReport(ctx, restored, "", nil, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = st.ClaimMailReport(ctx, "dmarc"); e != storage.ErrNotFound {
		t.Fatal("legacy report copied twice", e)
	}
}
