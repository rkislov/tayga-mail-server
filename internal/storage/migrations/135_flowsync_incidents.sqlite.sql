-- +goose Up
CREATE TABLE flowsync_incidents (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    stream_key TEXT NOT NULL,
    protocol TEXT NOT NULL,
    client TEXT NOT NULL,
    command TEXT NOT NULL,
    folder TEXT NOT NULL,
    since_ns INTEGER NOT NULL,
    last_ns INTEGER NOT NULL,
    failures INTEGER NOT NULL,
    last_request_id TEXT NOT NULL,
    PRIMARY KEY (user_id, stream_key)
);
CREATE INDEX flowsync_incidents_active ON flowsync_incidents(failures) WHERE failures >= 3;

-- +goose Down
DROP TABLE flowsync_incidents;
