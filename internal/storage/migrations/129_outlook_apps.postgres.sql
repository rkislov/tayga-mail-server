-- +goose Up
CREATE TABLE outlook_apps (
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 app_id TEXT NOT NULL,
 manifest BYTEA NOT NULL,
 enabled BOOLEAN NOT NULL DEFAULT TRUE,
 created_at TIMESTAMP NOT NULL,
 PRIMARY KEY(user_id,app_id)
);
-- +goose Down
DROP TABLE outlook_apps;
