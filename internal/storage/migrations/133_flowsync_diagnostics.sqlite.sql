-- +goose Up
CREATE TABLE flowsync_diagnostics (
    request_id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    occurred_ns INTEGER NOT NULL,
    summary TEXT NOT NULL,
    details TEXT NOT NULL
);
CREATE INDEX flowsync_diagnostics_owner ON flowsync_diagnostics(user_id, occurred_ns DESC);
CREATE INDEX flowsync_diagnostics_expiry ON flowsync_diagnostics(occurred_ns);

-- +goose Down
DROP TABLE flowsync_diagnostics;
