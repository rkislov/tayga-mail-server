-- +goose Up
ALTER TABLE calendar_video_meetings ADD COLUMN guest_token_hash TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE calendar_video_meetings DROP COLUMN guest_token_hash;
