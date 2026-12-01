package smtp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func recordClusterReport(st storage.Driver, kind, domain string, event any, count int64, log *slog.Logger) {
	data, err := json.Marshal(event)
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = st.AppendMailReportEvent(ctx, kind, domain, string(data), count)
	}
	if err != nil && log != nil {
		log.Warn("mail report event persistence failed", "kind", kind, "err", err)
	}
}

type clusterReportBuilder func(context.Context, *storage.MailReportJob) ([]string, []byte, error)

func runClusterReports(ctx context.Context, st storage.Driver, kind, from string, build clusterReportBuilder, log *slog.Logger) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		if err := sendClusterReports(ctx, st, kind, from, build); err != nil && ctx.Err() == nil && log != nil {
			log.Warn("cluster mail report retry", "kind", kind, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func sendClusterReports(ctx context.Context, st storage.Driver, kind, from string, build clusterReportBuilder) error {
	for i := 0; i < 32 && ctx.Err() == nil; i++ {
		jobCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		err := func() error {
			job, err := st.ClaimMailReport(jobCtx, kind)
			if err != nil {
				return err
			}
			to, data, err := build(jobCtx, job)
			if err != nil {
				return err
			}
			if len(to) > 0 {
				data = append([]byte("Message-ID: <report."+job.ID+"@tayga>\r\n"), data...)
			}
			return st.CommitMailReport(jobCtx, job, from, to, data)
		}()
		cancel()
		if err == storage.ErrNotFound {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}
func (r *dmarcReporter) buildClusterReport(ctx context.Context, job *storage.MailReportJob) ([]string, []byte, error) {
	var rows []*storage.DMARCAggRow
	for _, event := range job.Events {
		var ev dmarcEvent
		if err := json.Unmarshal([]byte(event.Payload), &ev); err != nil {
			return nil, nil, err
		}
		rows = append(rows, &storage.DMARCAggRow{Domain: job.Domain, Day: job.Day, SourceIP: ev.SourceIP, EnvelopeDomain: ev.EnvelopeDomain, HeaderFrom: ev.HeaderFrom, SPFResult: ev.SPFResult, DKIMResult: ev.DKIMResult, Disposition: ev.Disposition, Policy: ev.Policy, RUA: strings.Join(ev.RUA, ","), Count: int(event.Count)})
	}
	to := collectRUA(rows)
	if len(to) == 0 {
		return nil, nil, nil
	}
	begin, end, err := dayBoundsUnix(job.Day)
	if err != nil {
		return nil, nil, err
	}
	raw, err := buildAggregateXML(r.orgName, r.contact, r.hostname, job.Domain, begin, end, rows, job.ID)
	if err != nil {
		return nil, nil, err
	}
	gz, err := gzipBytes(raw)
	if err != nil {
		return nil, nil, err
	}
	filename := fmt.Sprintf("%s!%s!%d!%d!%s.xml.gz", r.hostname, job.Domain, begin, end, job.ID)
	data, err := buildReportMessage(r.contact, to, job.Domain, job.Day, filename, gz, job.ID)
	return to, data, err
}
func (r *tlsReporter) buildClusterReport(ctx context.Context, job *storage.MailReportJob) ([]string, []byte, error) {
	var events []*tlsEvent
	for _, event := range job.Events {
		var ev tlsEvent
		if err := json.Unmarshal([]byte(event.Payload), &ev); err != nil {
			return nil, nil, err
		}
		ev.Count = int(event.Count)
		events = append(events, &ev)
	}
	to, err := r.lookupRUAContext(ctx, job.Domain)
	if err != nil {
		return nil, nil, err
	}
	if len(to) == 0 {
		return nil, nil, nil
	}
	begin, end, err := dayBoundsUnix(job.Day)
	if err != nil {
		return nil, nil, err
	}
	body, err := buildTLSReportJSON(r.orgName, r.contact, r.hostname, job.Domain, time.Unix(begin, 0), time.Unix(end, 0), events, job.ID)
	if err != nil {
		return nil, nil, err
	}
	data, err := buildTLSReportMessage(r.contact, to, job.Domain, body, job.ID)
	return to, data, err
}
