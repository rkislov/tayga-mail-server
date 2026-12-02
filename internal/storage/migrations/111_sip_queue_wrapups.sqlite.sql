-- +goose Up
CREATE TABLE sip_queue_wrapups (
    call_id TEXT PRIMARY KEY REFERENCES sip_queue_calls(id) ON DELETE CASCADE,
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL,
    caller TEXT NOT NULL,
    until_ms BIGINT NOT NULL,
    completed_ms BIGINT NOT NULL DEFAULT 0,
    outcome TEXT NOT NULL DEFAULT '',
    note TEXT NOT NULL DEFAULT ''
);
CREATE INDEX sip_queue_wrapups_agent ON sip_queue_wrapups (tenant_id, user_id, until_ms DESC);
-- +goose Down
DROP TABLE sip_queue_wrapups;
