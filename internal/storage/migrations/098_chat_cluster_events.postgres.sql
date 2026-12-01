-- +goose Up
CREATE TABLE chat_cluster_events (
 id TEXT PRIMARY KEY,
 installation_id TEXT NOT NULL,
 payload TEXT NOT NULL,
 created_at BIGINT NOT NULL
);
CREATE INDEX chat_cluster_events_created ON chat_cluster_events(created_at);
-- +goose Down
DROP TABLE chat_cluster_events;
