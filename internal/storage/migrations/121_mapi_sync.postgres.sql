CREATE TABLE mapi_sync_counters (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    last_counter BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE mapi_sync_versions (
    user_id TEXT NOT NULL REFERENCES mapi_sync_counters(user_id) ON DELETE CASCADE,
    scope TEXT NOT NULL,
    object_id TEXT NOT NULL,
    object_key BIGINT NOT NULL,
    revision TEXT NOT NULL,
    content_counter BIGINT NOT NULL,
    read_state BOOLEAN NOT NULL,
    read_counter BIGINT NOT NULL,
    PRIMARY KEY (user_id, scope, object_id),
    UNIQUE (user_id, scope, object_key)
);
