-- +goose Up
CREATE TABLE directory_access (
 user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 checked_ms BIGINT NOT NULL,
 valid_until_ms BIGINT NOT NULL,
 revoked_ms BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX directory_access_due ON directory_access(valid_until_ms);
-- +goose Down
DROP TABLE directory_access;
