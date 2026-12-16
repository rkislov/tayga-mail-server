-- +goose Up
CREATE TABLE reliability_alerts (
    scope TEXT PRIMARY KEY,
    fingerprint TEXT NOT NULL,
    changed_ns BIGINT NOT NULL
);
-- +goose Down
DROP TABLE reliability_alerts;
