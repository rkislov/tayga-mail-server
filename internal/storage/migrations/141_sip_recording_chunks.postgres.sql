-- +goose Up
CREATE TABLE sip_recording_chunks (
    media_id TEXT NOT NULL REFERENCES sip_media(id) ON DELETE CASCADE,
    part INTEGER NOT NULL CHECK(part >= 0),
    pcm BYTEA NOT NULL,
    PRIMARY KEY (media_id, part)
);
-- +goose Down
DROP TABLE sip_recording_chunks;
