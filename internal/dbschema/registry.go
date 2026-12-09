// Package dbschema keeps the registry of SQL migrations that kilerstack applies
// to its own databases, and the runner that applies them.
//
// A feature package registers its SQL from init():
//
//	//go:embed sql/001_storage.sql
//	var storageSQL string
//
//	func init() {
//		dbschema.Register(dbschema.Migration{ID: "0100_storage", Target: dbschema.Template, SQL: storageSQL})
//	}
//
// Template migrations run on the kilerstack_template DB and on every existing
// project DB. New projects copy the template, so they start up to date.
// Meta migrations run on the kilerstack meta DB (projects, settings, ...).
// The SQL must be idempotent (IF NOT EXISTS, CREATE OR REPLACE): kilerstack may
// retry it. IDs sort lexicographically; use a numeric prefix (0100_, 0200_).
// A migration that is already recorded never runs again, so add a new ID for
// every change instead of editing an old one.
package dbschema

import (
	"fmt"
	"sort"
	"sync"

	"github.com/kilerstack/kilerstack/internal/names"
)

// Target selects the database a migration applies to.
type Target string

const (
	// Template: kilerstack_template and every project DB.
	Template Target = "template"
	// Meta: the kilerstack meta DB.
	Meta Target = "meta"
)

// Migration is one registered SQL script.
type Migration struct {
	ID     string
	Target Target
	SQL    string
}

var (
	mu       sync.Mutex
	registry = map[string]Migration{}
)

// Register adds a migration. It panics on an empty or duplicate ID, because
// that is a programming error found at start-up.
func Register(m Migration) {
	if m.ID == "" || m.SQL == "" {
		panic("dbschema: migration needs ID and SQL")
	}
	if m.Target != Template && m.Target != Meta {
		panic(fmt.Sprintf("dbschema: migration %q has invalid target %q", m.ID, m.Target))
	}
	// Migration SQL is written with the kilerstack names. A legacy run rewrites
	// them, so existing growbase databases keep their object names.
	m.SQL = names.Current().Rewrite(m.SQL)
	mu.Lock()
	defer mu.Unlock()
	if _, dup := registry[m.ID]; dup {
		panic(fmt.Sprintf("dbschema: duplicate migration ID %q", m.ID))
	}
	registry[m.ID] = m
}

// List returns the migrations for a target sorted by ID.
func List(t Target) []Migration {
	mu.Lock()
	defer mu.Unlock()
	var out []Migration
	for _, m := range registry {
		if m.Target == t {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
