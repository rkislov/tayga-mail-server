CREATE TABLE mapi_folder_properties (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    folder_id BIGINT NOT NULL,
    property_tag BIGINT NOT NULL,
    value BYTEA NOT NULL,
    PRIMARY KEY (user_id, folder_id, property_tag)
);
