CREATE TABLE mapi_replica_allocations (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    last_key BIGINT NOT NULL
);
CREATE TABLE mapi_replica_objects (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    object_key BIGINT NOT NULL,
    kind TEXT NOT NULL,
    source_key BIGINT NOT NULL DEFAULT 0,
    native_id TEXT NOT NULL,
    active BOOLEAN NOT NULL DEFAULT TRUE,
    PRIMARY KEY (user_id, object_key)
);
CREATE UNIQUE INDEX mapi_replica_objects_active
    ON mapi_replica_objects(user_id, kind, native_id) WHERE active;
CREATE TABLE mapi_replica_discarded (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    first_key BIGINT NOT NULL,
    last_key BIGINT NOT NULL,
    PRIMARY KEY (user_id, first_key)
);
