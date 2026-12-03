-- +goose Up
ALTER TABLE sip_queue_agents ADD COLUMN paused BOOLEAN NOT NULL DEFAULT FALSE CHECK (NOT paused OR joined);

-- +goose Down
ALTER TABLE sip_queue_agents DROP COLUMN paused;
