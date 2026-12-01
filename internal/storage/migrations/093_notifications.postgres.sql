-- +goose Up
CREATE TABLE notification_sequences (
 user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 last_sequence BIGINT NOT NULL DEFAULT 0
);
CREATE TABLE user_notifications (
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 sequence BIGINT NOT NULL,
 event_id TEXT NOT NULL,
 payload TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL,
 PRIMARY KEY(user_id,sequence), UNIQUE(user_id,event_id)
);
ALTER TABLE webpush_jobs ADD COLUMN lease_token TEXT NOT NULL DEFAULT '';
ALTER TABLE webpush_jobs ADD COLUMN lease_until BIGINT NOT NULL DEFAULT 0;
-- +goose Down
ALTER TABLE webpush_jobs DROP COLUMN lease_until;
ALTER TABLE webpush_jobs DROP COLUMN lease_token;
DROP TABLE user_notifications;
DROP TABLE notification_sequences;
