package migrations

import "embed"

// FS embeds all versioned PostgreSQL SQL migrations in lexicographical order.
//
//go:embed *.sql
var FS embed.FS
