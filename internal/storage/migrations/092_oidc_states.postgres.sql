-- +goose Up
CREATE TABLE oidc_states (
 token_hash TEXT PRIMARY KEY,
 domain TEXT NOT NULL,
 expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_oidc_states_expiry ON oidc_states(expires_at);
-- +goose Down
DROP TABLE oidc_states;
