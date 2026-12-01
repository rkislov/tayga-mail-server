-- +goose Up
CREATE TABLE runtime_observations (
 node_id TEXT NOT NULL, role TEXT NOT NULL, incarnation TEXT NOT NULL,
 hostname TEXT NOT NULL, state TEXT NOT NULL, services TEXT NOT NULL,
 observed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
 PRIMARY KEY(node_id,role)
);
-- +goose Down
DROP TABLE runtime_observations;
