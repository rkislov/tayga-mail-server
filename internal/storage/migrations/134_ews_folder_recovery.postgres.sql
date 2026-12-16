-- +goose Up
ALTER TABLE mailboxes ADD COLUMN ews_recovery_ns BIGINT NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE mailboxes DROP COLUMN ews_recovery_ns;
