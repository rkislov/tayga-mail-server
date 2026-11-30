-- +goose Up
CREATE TABLE chat_file_sources (
  file_id TEXT PRIMARY KEY REFERENCES chat_files(id) ON DELETE CASCADE,
  owner_id TEXT NOT NULL,
  object_id TEXT NOT NULL
);
CREATE TABLE space_products (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  domain_id TEXT NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
  space_id TEXT NOT NULL REFERENCES file_spaces(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK(kind IN ('boards','playbooks')),
  item_id TEXT NOT NULL,
  board_kind TEXT NOT NULL DEFAULT 'boards' CHECK (board_kind='boards'),
  board_id TEXT,
  CHECK (kind='playbooks' OR board_id IS NULL),
  PRIMARY KEY (tenant_id, domain_id, kind, item_id),
  UNIQUE (tenant_id, domain_id, space_id, kind, item_id),
  FOREIGN KEY (tenant_id, domain_id, space_id, board_kind, board_id)
    REFERENCES space_products(tenant_id, domain_id, space_id, kind, item_id)
    ON DELETE NO ACTION DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX space_products_by_space ON space_products(space_id);
-- +goose Down
DROP TABLE space_products;
DROP TABLE chat_file_sources;
