CREATE TABLE mapi_private_folders (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    folder_id INTEGER NOT NULL,
    parent_id INTEGER NOT NULL,
    display_name TEXT NOT NULL,
    name_key TEXT NOT NULL,
    folder_type INTEGER NOT NULL CHECK (folder_type IN (1, 2)),
    PRIMARY KEY (user_id, folder_id),
    UNIQUE (user_id, parent_id, name_key)
);
