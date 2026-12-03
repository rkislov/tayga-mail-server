-- +goose Up
ALTER TABLE sip_call_preferences ADD COLUMN call_waiting BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE sip_call_preferences DROP COLUMN call_waiting;
