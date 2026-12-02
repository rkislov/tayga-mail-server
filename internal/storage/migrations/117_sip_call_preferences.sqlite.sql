-- +goose Up
CREATE TABLE sip_call_preferences (
    user_id TEXT PRIMARY KEY REFERENCES sip_extensions(user_id) ON DELETE CASCADE,
    forward_user_id TEXT REFERENCES sip_extensions(user_id) ON DELETE SET NULL,
    do_not_disturb BOOLEAN NOT NULL DEFAULT FALSE,
    CHECK (forward_user_id IS NULL OR forward_user_id <> user_id)
);
CREATE INDEX sip_call_preferences_forward ON sip_call_preferences(forward_user_id);

-- +goose Down
DROP TABLE sip_call_preferences;
