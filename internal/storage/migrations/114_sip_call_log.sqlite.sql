-- +goose Up
CREATE TABLE sip_call_log (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    domain_id TEXT REFERENCES domains(id) ON DELETE SET NULL,
    started_ms INTEGER NOT NULL,
    direction TEXT NOT NULL,
    search_text TEXT NOT NULL,
    document TEXT NOT NULL
);
CREATE INDEX sip_call_log_tenant_time ON sip_call_log(tenant_id,started_ms DESC,id DESC);
CREATE INDEX sip_call_log_domain_time ON sip_call_log(domain_id,started_ms DESC,id DESC);
CREATE INDEX sip_call_log_time ON sip_call_log(started_ms);

-- +goose Down
DROP TABLE sip_call_log;
