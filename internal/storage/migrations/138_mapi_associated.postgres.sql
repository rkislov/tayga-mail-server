-- +goose Up
CREATE TABLE mapi_associated (
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 scope TEXT NOT NULL,
 object_key BIGINT NOT NULL,
 modified_ms BIGINT NOT NULL,
 props BYTEA NOT NULL,
 PRIMARY KEY (user_id,scope,object_key)
);
CREATE TABLE mapi_named_properties (
 user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 prop_id INTEGER NOT NULL CHECK(prop_id BETWEEN 36864 AND 45055),
 name BYTEA NOT NULL CHECK(length(name) BETWEEN 18 AND 272),
 PRIMARY KEY(user_id,prop_id),
 UNIQUE(user_id,name)
);
-- +goose Down
DROP TABLE mapi_named_properties;
DROP TABLE mapi_associated;
