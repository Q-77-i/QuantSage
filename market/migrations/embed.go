// Package migrations embeds the goose-compatible market schema SQL files so
// the Go market-core can apply and verify migrations without an external CLI.
package migrations

import "embed"

// FS contains the versioned SQL migration files in this directory.
//
//go:embed *.sql
var FS embed.FS
