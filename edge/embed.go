// Package edge embeds the TypeScript main worker that runs inside the shared
// edge-runtime container. internal/functions writes it to the data dir and
// mounts it into the container.
package edge

import _ "embed"

// MainIndexTS is the source of edge/main/index.ts.
//
//go:embed main/index.ts
var MainIndexTS []byte
