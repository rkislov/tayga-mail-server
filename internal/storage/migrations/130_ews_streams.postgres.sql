-- +goose Up
CREATE TABLE ews_streams (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at BIGINT NOT NULL,
    version BIGINT NOT NULL DEFAULT 0,
    state BYTEA NOT NULL
);
CREATE INDEX ews_streams_expiry ON ews_streams(expires_at);
CREATE INDEX ews_streams_owner ON ews_streams(user_id);

-- +goose Down
DROP TABLE ews_streams;
