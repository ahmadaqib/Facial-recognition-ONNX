// Package migrations embeds the SQL files; the server applies them in filename order on start.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
