-- +goose Up
-- SQLite keeps exact legacy timestamp ordering in Go. No unused write index.
SELECT 1;
-- +goose Down
SELECT 1;
