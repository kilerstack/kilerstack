// Package plugins embeds the plugin catalog of this repository: index.json
// and one directory per plugin (docs/plugins.md, "Install sources").
package plugins

import "embed"

// FS holds index.json and the plugin directories. "all:" keeps files whose
// names start with "_", so the embedded packages hash like the ones on disk.
//
//go:embed all:*
var FS embed.FS
