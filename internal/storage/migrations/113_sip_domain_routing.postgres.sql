-- +goose Up
CREATE TABLE sip_domain_routing (
    domain_id TEXT PRIMARY KEY REFERENCES domains(id) ON DELETE CASCADE,
    revision BIGINT NOT NULL,
    document TEXT NOT NULL
);

-- +goose Down
DROP TABLE sip_domain_routing;
