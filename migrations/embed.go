// Package migrations embeds Dockyard's SQL schema migrations so the control
// plane can apply them at startup without shipping loose files.
package migrations

import "embed"

// FS holds the ordered .sql migration files.
//
//go:embed *.sql
var FS embed.FS
