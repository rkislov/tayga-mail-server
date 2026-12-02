-- +goose Up
ALTER TABLE sip_trunk_calls ADD COLUMN trunk TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE sip_trunk_calls DROP COLUMN trunk;
