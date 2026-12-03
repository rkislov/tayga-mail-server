package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

type MailReportEvent struct {
	Payload string
	Count   int64
}
type MailReportJob struct {
	ID, Kind, Day, Domain string
	Events                []MailReportEvent
	LeaseToken            string `json:"-"`
}

func (s *Store) reportDay() string {
	if s.dialect == DialectPostgres {
		return `to_char(clock_timestamp() AT TIME ZONE 'UTC','YYYY-MM-DD')`
	}
	return `strftime('%Y-%m-%d','now')`
}
func (s *Store) AppendMailReportEvent(ctx context.Context, kind, domain, payload string, count int64) error {
	if (kind != "dmarc" && kind != "tlsrpt") || strings.TrimSpace(domain) == "" || len(domain) > 255 || !json.Valid([]byte(payload)) || len(payload) > 32768 || count <= 0 || count > 1000000000 {
		return fmt.Errorf("invalid mail report event")
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
	_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO mail_report_events(kind,day,domain,event_key,payload,count) VALUES(?,`+s.reportDay()+`,?,?,?,?) ON CONFLICT(kind,day,domain,event_key) DO UPDATE SET count=mail_report_events.count+excluded.count`), kind, strings.ToLower(domain), key, payload, count)
	return err
}

// A sealed snapshot survives producer/consumer crashes. Events arriving after
// sealing form a new batch, never disappear when a report is acknowledged.
func (s *Store) ClaimMailReport(ctx context.Context, kind string) (*MailReportJob, error) {
	if kind != "dmarc" && kind != "tlsrpt" {
		return nil, ErrUnauthorized
	}
	tx, err := s.beginJobWrite(ctx, "mail_report_jobs")
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if s.dialect == DialectPostgres {
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(1414353747,1380992338)`); err != nil {
			return nil, err
		}
	}
	job := &MailReportJob{Kind: kind, LeaseToken: NewID()}
	var raw string
	err = tx.QueryRowContext(ctx, s.rebind(`SELECT id,day,domain,data FROM mail_report_jobs WHERE kind=? AND lease_until<=`+s.jobClock()+` ORDER BY day,id LIMIT 1`), kind).Scan(&job.ID, &job.Day, &job.Domain, &raw)
	if err == nil {
		if err = json.Unmarshal([]byte(raw), &job.Events); err != nil {
			return nil, err
		}
	} else if err == sql.ErrNoRows {
		err = tx.QueryRowContext(ctx, s.rebind(`SELECT day,domain FROM mail_report_events WHERE kind=? AND day<`+s.reportDay()+` ORDER BY day,domain LIMIT 1`), kind).Scan(&job.Day, &job.Domain)
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		query := `SELECT event_key,payload,count FROM mail_report_events WHERE kind=? AND day=? AND domain=? ORDER BY event_key LIMIT 1000`
		if s.dialect == DialectPostgres {
			query += ` FOR UPDATE`
		}
		rows, e := tx.QueryContext(ctx, s.rebind(query), kind, job.Day, job.Domain)
		if e != nil {
			return nil, e
		}
		var keys []string
		for rows.Next() {
			var key string
			var ev MailReportEvent
			if e = rows.Scan(&key, &ev.Payload, &ev.Count); e != nil {
				rows.Close()
				return nil, e
			}
			keys = append(keys, key)
			job.Events = append(job.Events, ev)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return nil, e
		}
		if len(keys) == 0 {
			return nil, ErrNotFound
		}
		data, e := json.Marshal(job.Events)
		if e != nil {
			return nil, e
		}
		job.ID = NewID()
		if _, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO mail_report_jobs(id,kind,day,domain,data) VALUES(?,?,?,?,?)`), job.ID, kind, job.Day, job.Domain, string(data)); err != nil {
			return nil, err
		}
		for _, key := range keys {
			if _, err = tx.ExecContext(ctx, s.rebind(`DELETE FROM mail_report_events WHERE kind=? AND day=? AND domain=? AND event_key=?`), kind, job.Day, job.Domain, key); err != nil {
				return nil, err
			}
		}
	} else {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, s.rebind(`UPDATE mail_report_jobs SET lease_token=?,lease_until=`+s.jobClock()+`+120000 WHERE id=?`), job.LeaseToken, job.ID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return job, nil
}

// One transaction publishes all recipient copies and consumes the exact lease.
// A disconnected COMMIT can be retried without inserting another SMTP job.
func (s *Store) CommitMailReport(ctx context.Context, job *MailReportJob, from string, to []string, data []byte) error {
	if len(to) > 0 && len(data) == 0 {
		return fmt.Errorf("empty mail report")
	}
	tx, err := s.beginJobWrite(ctx, "mail_report_jobs")
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM mail_report_jobs WHERE id=? AND lease_token=? AND lease_token<>'' AND lease_until>`+s.jobClock()), job.ID, job.LeaseToken)
	if err = jobLeaseResult(res, err); err != nil {
		return err
	}
	now := time.Now().UTC()
	seen := map[string]bool{}
	for _, recipient := range to {
		recipient = strings.ToLower(strings.TrimSpace(recipient))
		if recipient == "" {
			return fmt.Errorf("empty mail report recipient")
		}
		if seen[recipient] {
			continue
		}
		seen[recipient] = true
		id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("mail-report:"+job.ID+":"+recipient)).String()
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO outbound_queue(id,envelope_from,envelope_to,message_id,data,attempts,max_attempts,next_attempt_at,last_error,created_at,updated_at) VALUES(?,?,?,?,?,0,8,?,'',?,?)`), id, from, recipient, "<report."+job.ID+"@tayga>", data, now, now, now)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ImportLegacyMailReports is provisioning-only, while old processes are stopped.
// Ordinary standalone migrations leave their original reporter data untouched.
func (s *Store) ImportLegacyMailReports(ctx context.Context) error {
	tx, err := s.beginJobWrite(ctx, "mail_report_jobs")
	if err != nil {
		return err
	}
	defer tx.Rollback()
	object := `json_object('Domain',domain,'SourceIP',source_ip,'EnvelopeDomain',envelope_domain,'HeaderFrom',header_from,'SPFResult',spf_result,'DKIMResult',dkim_result,'Disposition',disposition,'Policy',policy,'RUA',json_array(rua))`
	if s.dialect == DialectPostgres {
		object = `json_build_object('Domain',domain,'SourceIP',source_ip,'EnvelopeDomain',envelope_domain,'HeaderFrom',header_from,'SPFResult',spf_result,'DKIMResult',dkim_result,'Disposition',disposition,'Policy',policy,'RUA',ARRAY[rua])::text`
	}
	// WHERE also disambiguates SQLite's INSERT SELECT ON CONFLICT grammar.
	_, err = tx.ExecContext(ctx, `INSERT INTO mail_report_events(kind,day,domain,event_key,payload,count) SELECT 'dmarc',day,LOWER(domain),'legacy:'||id,`+object+`,count FROM dmarc_agg WHERE count>0 ON CONFLICT(kind,day,domain,event_key) DO NOTHING`)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM dmarc_agg`); err != nil {
		return err
	}
	return tx.Commit()
}
