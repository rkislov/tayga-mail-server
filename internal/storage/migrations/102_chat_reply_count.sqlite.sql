-- +goose Up
CREATE INDEX chat_posts_replies_count ON chat_posts(root_id) WHERE root_id<>'';
-- +goose Down
DROP INDEX chat_posts_replies_count;
