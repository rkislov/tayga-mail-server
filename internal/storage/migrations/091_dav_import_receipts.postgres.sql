-- +goose Up
CREATE TABLE migration_dav_receipts (
 job_id TEXT NOT NULL REFERENCES migration_jobs(id) ON DELETE CASCADE,
 remote_key TEXT NOT NULL, disposition TEXT NOT NULL,
 PRIMARY KEY(job_id,remote_key)
);
-- +goose Down
DROP TABLE migration_dav_receipts;
