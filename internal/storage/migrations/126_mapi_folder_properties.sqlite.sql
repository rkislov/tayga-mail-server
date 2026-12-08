CREATE TABLE mapi_folder_properties (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    folder_id INTEGER NOT NULL,
    property_tag INTEGER NOT NULL,
    value BLOB NOT NULL,
    PRIMARY KEY (user_id, folder_id, property_tag)
);
