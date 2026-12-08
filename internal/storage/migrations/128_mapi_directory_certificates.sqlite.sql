CREATE TABLE mapi_directory_certificates (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    property_tag INTEGER NOT NULL CHECK (property_tag IN (980422914, 2355761410)),
    value BLOB NOT NULL,
    PRIMARY KEY (user_id, property_tag)
);
