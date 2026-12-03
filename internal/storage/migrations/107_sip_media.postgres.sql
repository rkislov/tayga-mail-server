-- +goose Up
CREATE TABLE sip_media (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('voicemail','recording')),
    caller TEXT NOT NULL,
    recipient TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    seconds INTEGER NOT NULL,
    audio BYTEA NOT NULL
);
CREATE INDEX sip_media_listing ON sip_media (tenant_id, kind, created_at DESC);

-- +goose Down
DROP TABLE sip_media;
