-- +goose Up
CREATE TABLE mail_report_events (
 kind TEXT NOT NULL CHECK(kind IN ('dmarc','tlsrpt')), day TEXT NOT NULL,
 domain TEXT NOT NULL, event_key TEXT NOT NULL, payload TEXT NOT NULL,
 count BIGINT NOT NULL CHECK(count>0), PRIMARY KEY(kind,day,domain,event_key)
);
CREATE TABLE mail_report_jobs (
 id TEXT PRIMARY KEY, kind TEXT NOT NULL, day TEXT NOT NULL, domain TEXT NOT NULL,
 data TEXT NOT NULL, lease_token TEXT NOT NULL DEFAULT '', lease_until BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX mail_report_jobs_due ON mail_report_jobs(kind,lease_until,day,id);
-- +goose Down
DROP TABLE mail_report_jobs;
DROP TABLE mail_report_events;
