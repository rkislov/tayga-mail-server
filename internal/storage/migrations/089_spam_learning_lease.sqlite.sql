-- +goose Up
ALTER TABLE spam_learning_jobs ADD COLUMN lease_token TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE spam_learning_jobs DROP COLUMN lease_token;
