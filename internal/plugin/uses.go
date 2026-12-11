package plugin

// Calls between plugins. A plugin that lists another in requires (optional or
// not) may call the exports of that plugin: its login gets USAGE on the other
// plugin schema and EXECUTE on exactly the exported functions, while both are
// installed and enabled. Nothing else is granted between plugin logins.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// syncUses makes the rights between the plugin logins of a project match the
// manifests. self is the plugin being applied (its record may not be written
// yet, or may be about to go); on tells whether it is enabled.
func (s *Service) syncUses(ctx context.Context, tx pgx.Tx, p *project.Project, self *Manifest, on bool) error {
	recs, err := s.records(ctx, p.Ref)
	if err != nil {
		return err
	}
	type plug struct {
		m  *Manifest
		on bool
	}
	plugs := map[string]plug{}
	for _, r := range recs {
		plugs[r.ID] = plug{m: r.Manifest, on: !r.Disabled && !r.Orphaned && r.Manifest != nil}
	}
	plugs[self.ID] = plug{m: self, on: on}
	ids := make([]string, 0, len(plugs))
	for id := range plugs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	logins, err := existingRoles(ctx, tx, loginsOf(p.DBName, ids))
	if err != nil {
		return err
	}
	// Revoke everything between plugin logins, then grant what the manifests say.
	for _, x := range ids {
		var exists bool
		if err := tx.QueryRow(ctx, `select exists(select from pg_namespace where nspname = $1)`, SchemaName(x)).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			continue
		}
		others := slices.DeleteFunc(slices.Clone(logins), func(l string) bool { return l == LoginName(p.DBName, x) })
		if len(others) == 0 {
			continue
		}
		schema := pg.QuoteIdent(SchemaName(x))
		for _, q := range []string{
			"revoke usage on schema " + schema + " from " + quoteList(others),
			"revoke execute on all routines in schema " + schema + " from " + quoteList(others),
		} {
			if _, err := tx.Exec(ctx, q); err != nil {
				return err
			}
		}
	}
	for _, b := range ids {
		pb := plugs[b]
		if !pb.on || !slices.Contains(logins, LoginName(p.DBName, b)) {
			continue
		}
		for _, req := range pb.m.Requires {
			px, ok := plugs[req.ID]
			if !ok || !px.on || len(px.m.Exports) == 0 {
				continue
			}
			if err := grantUses(ctx, tx, LoginName(p.DBName, b), px.m); err != nil {
				return fmt.Errorf("plugin %s uses %s: %w", b, req.ID, err)
			}
		}
	}
	return nil
}

func loginsOf(db string, ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = LoginName(db, id)
	}
	return out
}

// grantUses lets login call the exports of plugin x (those that exist).
func grantUses(ctx context.Context, tx pgx.Tx, login string, x *Manifest) error {
	var fns []string
	for _, e := range x.Exports {
		var sig *string
		if err := tx.QueryRow(ctx, `select to_regprocedure($1)::text`, e).Scan(&sig); err != nil {
			return err
		}
		if sig != nil {
			fns = append(fns, *sig)
		}
	}
	if len(fns) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, "grant usage on schema "+pg.QuoteIdent(SchemaName(x.ID))+" to "+pg.QuoteIdent(login)); err != nil {
		return err
	}
	for _, f := range fns {
		if _, err := tx.Exec(ctx, "grant execute on function "+f+" to "+pg.QuoteIdent(login)); err != nil {
			return err
		}
	}
	return nil
}

// checkRequiredBy refuses to uninstall a plugin that another installed plugin
// requires (not optional).
func (s *Service) checkRequiredBy(ctx context.Context, ref, id string) error {
	recs, err := s.records(ctx, ref)
	if err != nil {
		return err
	}
	var by []string
	for _, r := range recs {
		if r.Orphaned || r.Manifest == nil || r.ID == id {
			continue
		}
		for _, req := range r.Manifest.Requires {
			if req.ID == id && !req.Optional {
				by = append(by, r.ID)
			}
		}
	}
	if len(by) > 0 {
		return refuse(409, "plugin %s is required by %s: uninstall %s first", id, strings.Join(by, ", "), strings.Join(by, ", "))
	}
	return nil
}
