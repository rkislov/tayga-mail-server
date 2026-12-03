package smtp

import (
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/mail"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestClusterReportsPostgres(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	exerciseClusterReports(t, st)
}
func TestClusterReportsSQLiteRestart(t *testing.T) {
	cfg := config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "db")}}
	st, e := storage.Open(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	// Record with one process, reopen the database, and run another mail worker.
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reporter := newDMARCReporter(st, "test", "reports@mail.test", "mail.test", time.Hour, true, false, log)
	reporter.clusterStore = st
	reporter.Record(&dmarcEvent{Domain: "restart.test", SourceIP: "192.0.2.1", RUA: []string{"mailto:restart@example.net"}})
	if e = st.Close(); e != nil {
		t.Fatal(e)
	}
	st, e = storage.Open(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer st.Close()
	exerciseClusterReports(t, st)
}
func exerciseClusterReports(t *testing.T, st storage.Driver) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := config.Default()
	cfg.Cluster.Role = "backend"
	cfg.Cluster.MailSharding = true
	cfg.Cluster.RuntimeMailWorker = true
	cfg.SMTP.MX = ""
	cfg.SMTP.Submission = ""
	cfg.SMTP.SMTPS = ""
	cfg.SMTP.Queue.Enabled = true
	cfg.SMTP.Queue.PollInterval = time.Hour
	// Outbound workers do not poll during this test. No external SMTP is used.
	cfg.SMTP.Relay.Host = "127.0.0.1:1"
	cfg.DMARC.Enabled = true
	cfg.DMARC.Report.Enabled = true
	cfg.DMARC.Report.Failure = false
	cfg.SMTP.TLSRPT.Enabled = true
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := New(cfg, logger, st, nil, nil, nil, nil, nil, nil)
	b := New(cfg, logger, st, nil, nil, nil, nil, nil, nil)
	if a.dmarcReport.clusterStore == nil || a.tlsrpt.clusterStore == nil {
		t.Fatal("cluster mail report producers not wired")
	}
	for _, server := range []*Server{a, b} {
		server.dmarcReport.Record(&dmarcEvent{Domain: "report.test", SourceIP: "192.0.2.1", EnvelopeFrom: "private-user@report.test", RUA: []string{"mailto:a@example.net", "mailto:b@example.net"}, SPFResult: "pass", DKIMResult: "pass", HeaderFrom: "report.test"})
		server.tlsrpt.Record(&tlsEvent{PolicyDomain: "tls.test", MXHost: "mx.tls.test", ResultType: "successful-session", Count: 2})
		if len(server.dmarcReport.buf) != 0 || len(server.tlsrpt.buf) != 0 {
			t.Fatal("cluster event stranded in process memory")
		}
	}
	var private int
	if e := st.DB().QueryRow(`SELECT COUNT(*) FROM mail_report_events WHERE payload LIKE '%private-user%'`).Scan(&private); e != nil || private != 0 {
		t.Fatal("envelope address persisted unnecessarily", private, e)
	}
	if _, e := st.DB().Exec(`UPDATE mail_report_events SET day='2000-01-01'`); e != nil {
		t.Fatal(e)
	}
	b.tlsrpt.lookupTXT = func(string) ([]string, error) { return []string{"v=TLSRPTv1; rua=mailto:tls@example.net"}, nil }
	if e := b.Start(ctx); e != nil {
		t.Fatal(e)
	}
	// RuntimeMailWorker used to suppress both reporters. Their startup must now
	// seal persisted events and queue reports independently of workspace.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var pending int
		if e := st.DB().QueryRow(`SELECT (SELECT COUNT(*) FROM mail_report_events)+(SELECT COUNT(*) FROM mail_report_jobs)`).Scan(&pending); e != nil {
			t.Fatal(e)
		}
		if pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("mail-worker reporters did not drain persisted events")
		}
		time.Sleep(10 * time.Millisecond)
	}
	items, e := st.ListOutbound(ctx, 50)
	if e != nil {
		t.Fatal(e)
	}
	seenDMARC, seenTLS := 0, 0
	for _, item := range items {
		message, e := mail.ReadMessage(strings.NewReader(string(item.Data)))
		if e != nil {
			t.Fatal(e)
		}
		if !strings.Contains(message.Header.Get("Subject"), strings.TrimSuffix(strings.TrimPrefix(item.MessageID, "<report."), "@tayga>")) {
			t.Fatal("subject report ID changed")
		}
		if message.Header.Get("Message-ID") != item.MessageID || !strings.HasPrefix(item.MessageID, "<report.") {
			t.Fatal("unstable report message ID")
		}
		_, params, e := mime.ParseMediaType(message.Header.Get("Content-Type"))
		if e != nil {
			t.Fatal(e)
		}
		reader := multipart.NewReader(message.Body, params["boundary"])
		for {
			part, e := reader.NextPart()
			if e == io.EOF {
				break
			}
			if e != nil {
				t.Fatal(e)
			}
			typ, _, e := mime.ParseMediaType(part.Header.Get("Content-Type"))
			if e != nil {
				t.Fatal(e)
			}
			if typ == "application/gzip" {
				compressed, e := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, part))
				if e != nil {
					t.Fatal(e)
				}
				body, e := io.ReadAll(compressed)
				compressed.Close()
				if e != nil {
					t.Fatal(e)
				}
				var report feedbackXML
				if e = xml.Unmarshal(body, &report); e != nil {
					t.Fatal(e)
				}
				if report.PolicyPublished.Domain == "report.test" {
					seenDMARC++
					if len(report.Records) != 1 || report.Records[0].Row.Count != 2 || !strings.Contains(item.MessageID, report.ReportMetadata.ReportID) {
						t.Fatal("DMARC aggregate or snapshot ID mismatch", string(body))
					}
				}
			}
			if typ == "application/tlsrpt+json" {
				body, e := io.ReadAll(part)
				if e != nil {
					t.Fatal(e)
				}
				var report tlsReportJSON
				if e = json.Unmarshal(body, &report); e != nil || len(report.Policies) != 1 || report.Policies[0].Summary.TotalSuccessfulSessionCount != 4 || !strings.Contains(item.MessageID, report.ReportID) {
					t.Fatal("TLS aggregate or snapshot ID mismatch", string(body), e)
				}
				seenTLS++
			}
		}
	}
	if seenDMARC != 2 || seenTLS != 1 {
		t.Fatal("report recipients/counts", seenDMARC, seenTLS, len(items))
	}
	cancel()
}
