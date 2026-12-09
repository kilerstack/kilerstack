// Package features links the feature packages into the binary.
//
// A feature package registers its SQL (dbschema), gateway routes (gateway),
// admin routes (admin) and project hooks (project) from init(). Go only runs
// init() for imported packages, so each feature adds ONE file here with a
// blank import, for example internal/features/storage.go:
//
//	package features
//
//	import _ "github.com/kilerstack/kilerstack/internal/storage"
//
// One file per feature keeps parallel work free of merge conflicts.
package features
