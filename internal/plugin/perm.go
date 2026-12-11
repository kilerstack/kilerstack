package plugin

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/kilerstack/kilerstack/internal/functions/runner"
)

// Permission kinds of version 1.
const (
	PermRead  = "read"
	PermWrite = "write"
	PermNet   = "net"
	PermCron  = "cron"
)

// Permission is one parsed permission string.
type Permission struct {
	Kind    string   // read, write, net, cron
	Schema  string   // read, write
	Table   string   // read, write
	Columns []string // read, write; nil: the whole table (sorted)
	Host    string   // net: host or host:port, lower case
}

// String is the normalized permission string.
func (p Permission) String() string {
	switch p.Kind {
	case PermRead, PermWrite:
		s := p.Kind + ":" + p.Schema + "." + p.Table
		if p.Columns != nil {
			s += "(" + strings.Join(p.Columns, ",") + ")"
		}
		return s
	case PermNet:
		return "net:" + p.Host
	}
	return p.Kind
}

// QualifiedTable is schema.table of a read or write permission.
func (p Permission) QualifiedTable() string { return p.Schema + "." + p.Table }

// deniedSchemas are schemas no plugin permission or trigger may name. auth
// and public are allowed; other schemas of the project are allowed when they
// exist. plugin_* (every plugin, the plugin's own included) and pg_* are
// refused too.
var deniedSchemas = map[string]bool{
	"information_schema": true, "storage": true, "vault": true, "cron": true, "net": true, "realtime": true,
	"supabase_functions": true, "_realtime": true, "extensions": true, "graphql": true, "graphql_public": true,
	"pgbouncer": true, "pgsodium": true, "pgsodium_masks": true, "supabase_migrations": true, "_analytics": true,
	"_supavisor": true,
}

// checkSchema returns why a plugin may not name a schema, or nil.
func checkSchema(schema string) error {
	switch {
	case strings.HasPrefix(schema, "plugin_"):
		return fmt.Errorf("schema %s belongs to a plugin: a plugin cannot name a plugin schema (its own is implicit)", schema)
	case strings.HasPrefix(schema, "pg_") || deniedSchemas[schema]:
		return fmt.Errorf("schema %s is a system schema that plugins cannot touch", schema)
	}
	return nil
}

// ParsePermission reads one permission string.
func ParsePermission(s string) (Permission, error) {
	kind, rest, hasArg := strings.Cut(strings.TrimSpace(s), ":")
	switch kind {
	case PermCron:
		if hasArg {
			return Permission{}, errors.New(`"cron" takes no argument`)
		}
		return Permission{Kind: PermCron}, nil
	case PermNet:
		if rest == "" {
			return Permission{}, errors.New("net needs a host: net:<host> or net:<host>:<port>")
		}
		if strings.ContainsAny(rest, "*/") {
			return Permission{}, fmt.Errorf("net:%s: wildcards and paths are not allowed; name one host", rest)
		}
		h, err := runner.NormalizeHost(rest)
		if err != nil {
			return Permission{}, fmt.Errorf("net:%s: %v", rest, err)
		}
		return Permission{Kind: PermNet, Host: h}, nil
	case PermRead, PermWrite:
		if rest == "" {
			return Permission{}, fmt.Errorf("%s needs a table: %s:<schema>.<table>[(<columns>)]", kind, kind)
		}
		return parseTablePerm(kind, rest)
	case "":
		return Permission{}, errors.New("empty permission")
	}
	return Permission{}, fmt.Errorf("unknown permission %q (version 1 knows read:, write:, net:, cron)", kind)
}

func parseTablePerm(kind, rest string) (Permission, error) {
	p := Permission{Kind: kind}
	name, cols, hasCols := strings.Cut(rest, "(")
	if hasCols {
		if !strings.HasSuffix(cols, ")") {
			return p, fmt.Errorf("%s:%s: the column list must end with )", kind, rest)
		}
		cols = strings.TrimSuffix(cols, ")")
		p.Columns = []string{}
		for _, c := range strings.Split(cols, ",") {
			c = strings.TrimSpace(c)
			if !identRe.MatchString(c) {
				return p, fmt.Errorf("%s:%s: %q is not a column name (lower case, unquoted)", kind, rest, c)
			}
			if slices.Contains(p.Columns, c) {
				return p, fmt.Errorf("%s:%s: column %s is listed twice", kind, rest, c)
			}
			p.Columns = append(p.Columns, c)
		}
		sort.Strings(p.Columns)
	}
	schema, table, ok := strings.Cut(strings.TrimSpace(name), ".")
	if !ok || !identRe.MatchString(schema) || !identRe.MatchString(table) {
		return p, fmt.Errorf("%s:%s: use <schema>.<table> with lower case, unquoted names", kind, rest)
	}
	if err := checkSchema(schema); err != nil {
		return p, fmt.Errorf("%s:%s: %v", kind, rest, err)
	}
	p.Schema, p.Table = schema, table
	return p, nil
}

// covers reports whether permission a already grants everything b grants.
func (a Permission) covers(b Permission) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case PermNet:
		return a.Host == b.Host
	case PermCron:
		return true
	}
	if a.Schema != b.Schema || a.Table != b.Table {
		return false
	}
	if a.Columns == nil {
		return true // the whole table
	}
	if b.Columns == nil {
		return false
	}
	for _, c := range b.Columns {
		if !slices.Contains(a.Columns, c) {
			return false
		}
	}
	return true
}

// PermissionIncrease lists what the new manifest asks for that the old one
// did not grant: permissions, triggers, exported functions and other plugins
// whose exports it calls (uses:<id>). An update with a non-empty list
// needs the user's approval.
func PermissionIncrease(old, new *Manifest) []string {
	var out []string
	for _, n := range new.perms {
		covered := false
		for _, o := range old.perms {
			if o.covers(n) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, n.String())
		}
	}
	for _, t := range new.Triggers {
		found := false
		for _, o := range old.Triggers {
			if o.Table == t.Table && o.Run == t.Run && subset(t.Events, o.Events) {
				found = true
				break
			}
		}
		if !found {
			out = append(out, "trigger:"+t.Table+"("+strings.Join(t.Events, ",")+")->"+t.Run)
		}
	}
	for _, e := range new.Exports {
		if !slices.Contains(old.Exports, e) {
			out = append(out, "export:"+e)
		}
	}
	for _, r := range new.Requires {
		if !slices.ContainsFunc(old.Requires, func(o Require) bool { return o.ID == r.ID }) {
			out = append(out, "uses:"+r.ID)
		}
	}
	return out
}

func subset(a, b []string) bool {
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

// hasPerm reports whether the manifest has a permission of a kind.
func (m *Manifest) hasPerm(kind string) bool {
	for _, p := range m.perms {
		if p.Kind == kind {
			return true
		}
	}
	return false
}

// NetHosts lists the net: hosts of the manifest.
func (m *Manifest) NetHosts() []string {
	out := []string{}
	for _, p := range m.perms {
		if p.Kind == PermNet {
			out = append(out, p.Host)
		}
	}
	return out
}

// TablePerms lists the read: and write: permissions.
func (m *Manifest) TablePerms() []Permission {
	var out []Permission
	for _, p := range m.perms {
		if p.Kind == PermRead || p.Kind == PermWrite {
			out = append(out, p)
		}
	}
	return out
}
