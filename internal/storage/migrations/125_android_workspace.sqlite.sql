-- +goose Up
CREATE TABLE android_devices (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    invite_hash TEXT UNIQUE,
    invite_expires_at BIGINT NOT NULL,
    credential_hash TEXT UNIQUE,
    label TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('invited','active','blocked','wipe_pending','wipe_sent','revoked')),
    created_at BIGINT NOT NULL,
    last_seen BIGINT NOT NULL DEFAULT 0,
    os_version TEXT NOT NULL DEFAULT '',
    app_version TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    idle_seconds INTEGER NOT NULL DEFAULT 300 CHECK (idle_seconds BETWEEN 30 AND 1800),
    allow_camera BOOLEAN NOT NULL DEFAULT TRUE,
    allow_microphone BOOLEAN NOT NULL DEFAULT TRUE,
    updated_by TEXT NOT NULL
);
CREATE INDEX android_devices_user ON android_devices(user_id);
ALTER TABLE oauth_tokens ADD COLUMN android_device_id TEXT REFERENCES android_devices(id) ON DELETE CASCADE;

-- +goose Down
ALTER TABLE oauth_tokens DROP COLUMN android_device_id;
DROP TABLE android_devices;
