-- +goose Up
ALTER TABLE outbound_queue ADD COLUMN lease_token TEXT NOT NULL DEFAULT '';
ALTER TABLE outbound_queue ADD COLUMN lease_until BIGINT NOT NULL DEFAULT 0;
CREATE INDEX outbound_queue_due_lease ON outbound_queue(next_attempt_at,lease_until);
-- +goose Down
DROP INDEX outbound_queue_due_lease;
ALTER TABLE outbound_queue DROP COLUMN lease_until;
ALTER TABLE outbound_queue DROP COLUMN lease_token;
