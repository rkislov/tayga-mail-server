-- +goose Up
CREATE TABLE calendar_video_meetings (
    event_id TEXT PRIMARY KEY REFERENCES calendar_objects(id) ON DELETE CASCADE,
    room TEXT NOT NULL UNIQUE,
    organizer_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX calendar_video_meetings_owner ON calendar_video_meetings(organizer_user_id);

-- +goose Down
DROP TABLE calendar_video_meetings;
