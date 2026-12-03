-- +goose Up
ALTER TABLE migration_jobs ADD COLUMN lease_token TEXT NOT NULL DEFAULT '';
ALTER TABLE migration_jobs ADD COLUMN lease_until BIGINT NOT NULL DEFAULT 0;
CREATE TABLE migration_imap_receipts (
 job_id TEXT NOT NULL REFERENCES migration_jobs(id) ON DELETE CASCADE,
 remote_key TEXT NOT NULL, disposition TEXT NOT NULL,
 PRIMARY KEY(job_id,remote_key)
);
-- +goose Down
DROP TABLE migration_imap_receipts;
ALTER TABLE migration_jobs DROP COLUMN lease_until;
ALTER TABLE migration_jobs DROP COLUMN lease_token;
