package migrations

import "embed"

// Files contains Ampule's ordered PostgreSQL migrations.
//
//go:embed *.sql
var Files embed.FS
