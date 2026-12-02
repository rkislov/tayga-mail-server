-- +goose Up
CREATE TABLE sip_queue_callbacks (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    extension TEXT NOT NULL,
    number TEXT NOT NULL,
    user_id TEXT NOT NULL DEFAULT '',
    queued_ms BIGINT NOT NULL,
    expires_ms BIGINT NOT NULL,
    status TEXT NOT NULL DEFAULT 'waiting',
    reason TEXT NOT NULL DEFAULT '',
    finished_ms BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX sip_queue_callbacks_overview ON sip_queue_callbacks(tenant_id, queued_ms DESC, id);
CREATE UNIQUE INDEX sip_queue_callbacks_pending ON sip_queue_callbacks(tenant_id, extension, number)
    WHERE status IN ('waiting','dialing');
-- +goose Down
DROP TABLE sip_queue_callbacks;
