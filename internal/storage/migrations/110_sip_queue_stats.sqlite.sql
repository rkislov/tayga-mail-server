-- +goose Up
CREATE TABLE sip_queue_calls (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    queue_extension TEXT NOT NULL,
    queued_at_ms BIGINT NOT NULL,
    answered BOOLEAN NOT NULL,
    wait_ms BIGINT NOT NULL,
    talk_ms BIGINT NOT NULL
);
CREATE INDEX sip_queue_calls_period ON sip_queue_calls (tenant_id, queued_at_ms);

CREATE TABLE sip_queue_call_agents (
    call_id TEXT NOT NULL REFERENCES sip_queue_calls(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL,
    agent_extension TEXT NOT NULL,
    answered BOOLEAN NOT NULL,
    PRIMARY KEY (call_id, user_id)
);

-- +goose Down
DROP TABLE sip_queue_call_agents;
DROP TABLE sip_queue_calls;
