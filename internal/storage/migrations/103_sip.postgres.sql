-- +goose Up
CREATE TABLE sip_extensions (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    extension TEXT NOT NULL,
    digest_sha256 TEXT NOT NULL,
    digest_md5 TEXT NOT NULL,
    credential_id TEXT NOT NULL,
    UNIQUE (tenant_id, extension)
);

CREATE TABLE sip_calls (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    caller_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    callee_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    caller_extension TEXT NOT NULL,
    callee_extension TEXT NOT NULL,
    started_at BIGINT NOT NULL,
    answered_at BIGINT NOT NULL,
    ended_at BIGINT NOT NULL,
    status INTEGER NOT NULL
);
CREATE INDEX sip_calls_caller ON sip_calls (caller_id, started_at DESC);
CREATE INDEX sip_calls_callee ON sip_calls (callee_id, started_at DESC);

-- +goose Down
DROP TABLE sip_calls;
DROP TABLE sip_extensions;
