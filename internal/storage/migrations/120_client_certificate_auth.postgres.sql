-- +goose Up
CREATE TABLE client_certificate_policy (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    enabled BOOLEAN NOT NULL,
    revision BIGINT NOT NULL
);
CREATE TABLE client_certificates (
    fingerprint TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES client_certificate_policy(user_id) ON DELETE CASCADE,
    revision BIGINT NOT NULL,
    label TEXT NOT NULL,
    platform TEXT NOT NULL,
    issued_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL,
    revoked BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX client_certificates_user ON client_certificates (user_id, issued_at);

-- +goose Down
DROP TABLE client_certificates;
DROP TABLE client_certificate_policy;
