-- +goose Up
CREATE TABLE sip_trunk_calls (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    direction TEXT NOT NULL CHECK (direction IN ('inbound','outbound')),
    did TEXT NOT NULL DEFAULT '',
    caller_extension TEXT NOT NULL,
    callee_extension TEXT NOT NULL,
    started_at BIGINT NOT NULL,
    answered_at BIGINT NOT NULL,
    ended_at BIGINT NOT NULL,
    status INTEGER NOT NULL
);
CREATE INDEX sip_trunk_calls_user ON sip_trunk_calls (user_id, started_at DESC);

-- +goose Down
DROP TABLE sip_trunk_calls;
