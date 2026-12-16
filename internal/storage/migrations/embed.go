package migrations

import "embed"

// FS holds SQL migration files for sqlite and postgres.
//
// The legacy directory is only used to preserve old tables during offline transfer.
//
//go:embed *.sql legacy/*.sql
var FS embed.FS
