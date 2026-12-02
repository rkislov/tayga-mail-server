-- +goose Up
CREATE TABLE sip_queue_agents (
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    queue_extension TEXT NOT NULL,
    joined BOOLEAN NOT NULL,
    PRIMARY KEY (tenant_id, user_id, queue_extension)
);

-- +goose Down
DROP TABLE sip_queue_agents;
