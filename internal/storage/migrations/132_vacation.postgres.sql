-- +goose Up
CREATE TABLE vacation_settings (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    revision TEXT NOT NULL,
    state TEXT NOT NULL,
    external_audience TEXT NOT NULL,
    subject TEXT NOT NULL,
    internal_reply TEXT NOT NULL,
    external_reply TEXT NOT NULL,
    start_at BIGINT NOT NULL,
    end_at BIGINT NOT NULL
);

CREATE TABLE vacation_replies (
    user_id TEXT NOT NULL REFERENCES vacation_settings(user_id) ON DELETE CASCADE,
    revision TEXT NOT NULL,
    sender TEXT NOT NULL,
    PRIMARY KEY (user_id, revision, sender)
);

-- +goose Down
DROP TABLE vacation_replies;
DROP TABLE vacation_settings;
