-- +goose Up
CREATE TABLE sip_routing_lock (id INTEGER PRIMARY KEY, generation BIGINT NOT NULL);
INSERT INTO sip_routing_lock (id,generation) VALUES (1,0);
CREATE TABLE sip_routing (
    tenant_id TEXT PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
    revision BIGINT NOT NULL,
    document TEXT NOT NULL
);

-- +goose Down
DROP TABLE sip_routing;
DROP TABLE sip_routing_lock;
