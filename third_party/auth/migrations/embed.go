// Package migrations embeds the GoTrue SQL migrations.
//
// Added for kilerstack. Upstream embeds them in package main (main.go).
package migrations

import "embed"

// FS holds every *.sql migration of this GoTrue version.
//
//go:embed *.sql
var FS embed.FS
