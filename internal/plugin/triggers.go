package plugin

// Triggers and cron jobs. kilerstack creates both as superuser from the
// manifest; the plugin login cannot create a trigger on a table it does not
// own, nor write cron.job.

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/pg"
)

// firingRoles may fire plugin triggers: they write the tables of a project.
// They get USAGE on the plugin schema and EXECUTE on the trigger functions.
var firingRoles = []string{"anon", "authenticated", "service_role", "postgres", "supabase_auth_admin"}

// existingRoles filters names to the roles that exist in the cluster.
func existingRoles(ctx context.Context, tx pgx.Tx, roles []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select rolname from pg_roles where rolname = any($1) order by rolname`, roles)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func quoteList(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = pg.QuoteIdent(n)
	}
	return strings.Join(q, ", ")
}

// dropTriggers removes every trigger of the plugin (plugin_<_id>__<n>) and
// the rights the firing roles had on the plugin schema: USAGE and EXECUTE on
// every function, so exported functions are revoked too.
func dropTriggers(ctx context.Context, tx pgx.Tx, id string) error {
	rows, err := tx.Query(ctx, `select format('%I on %s', tgname, tgrelid::regclass::text) from pg_trigger
		where not tgisinternal and tgname ~ ('^' || $1 || '__[0-9]+$')`, "plugin_"+underscored(id))
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, t := range list {
		if _, err := tx.Exec(ctx, "drop trigger if exists "+t); err != nil {
			return err
		}
	}
	roles, err := existingRoles(ctx, tx, firingRoles)
	if err != nil || len(roles) == 0 {
		return err
	}
	schema := pg.QuoteIdent(SchemaName(id))
	var exists bool
	if err := tx.QueryRow(ctx, `select exists(select from pg_namespace where nspname = $1)`, SchemaName(id)).Scan(&exists); err != nil || !exists {
		return err
	}
	for _, q := range []string{
		"revoke usage on schema " + schema + " from " + quoteList(roles),
		"revoke execute on all functions in schema " + schema + " from " + quoteList(roles),
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// triggerSQL is the CREATE TRIGGER of the n-th trigger (from 1).
func triggerSQL(id string, n int, t Trigger) string {
	schema, table, _ := strings.Cut(t.Table, ".")
	fs, fn, _ := strings.Cut(t.Run, ".")
	ev := make([]string, len(t.Events))
	for i, e := range t.Events {
		ev[i] = strings.ToUpper(e)
	}
	return fmt.Sprintf("create trigger %s after %s on %s.%s for each row execute function %s.%s()",
		pg.QuoteIdent(TriggerName(id, n)), strings.Join(ev, " or "), pg.QuoteIdent(schema), pg.QuoteIdent(table),
		pg.QuoteIdent(fs), pg.QuoteIdent(fn))
}

// createTriggers checks the tables and functions of the manifest triggers and
// creates them. Each function must be a trigger function in the plugin
// schema, SECURITY DEFINER and owned by the plugin login: the trigger fires
// for every caller, and an invoker function would get the caller's rights.
func createTriggers(ctx context.Context, tx pgx.Tx, login string, m *Manifest) error {
	if len(m.Triggers) == 0 {
		return nil
	}
	roles, err := existingRoles(ctx, tx, firingRoles)
	if err != nil {
		return err
	}
	for i, t := range m.Triggers {
		schema, table, _ := strings.Cut(t.Table, ".")
		var kind string
		err := tx.QueryRow(ctx, `select c.relkind::text from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where n.nspname = $1 and c.relname = $2`, schema, table).Scan(&kind)
		if err == pgx.ErrNoRows || (err == nil && kind != "r" && kind != "p") {
			return fmt.Errorf("triggers[%d]: table %s does not exist in this project (or is not a table)", i, t.Table)
		}
		if err != nil {
			return err
		}
		fs, fn, _ := strings.Cut(t.Run, ".")
		var secdef, owned, isTrigger bool
		err = tx.QueryRow(ctx, `select p.prosecdef, p.proowner = (select oid from pg_roles where rolname = $3),
				p.prorettype = 'trigger'::regtype
			from pg_proc p join pg_namespace n on n.oid = p.pronamespace
			where n.nspname = $1 and p.proname = $2 and p.pronargs = 0`, fs, fn, login).Scan(&secdef, &owned, &isTrigger)
		switch {
		case err == pgx.ErrNoRows:
			return fmt.Errorf("triggers[%d]: function %s() does not exist; create it in a migration", i, t.Run)
		case err != nil:
			return err
		case !isTrigger:
			return fmt.Errorf("triggers[%d]: %s() must return trigger", i, t.Run)
		case !secdef || !owned:
			return fmt.Errorf("triggers[%d]: %s() must be SECURITY DEFINER and owned by the plugin login: "+
				"the trigger fires for every caller and must run with the plugin's rights", i, t.Run)
		}
		if _, err := tx.Exec(ctx, triggerSQL(m.ID, i+1, t)); err != nil {
			return fmt.Errorf("triggers[%d]: %w", i, err)
		}
		if len(roles) > 0 {
			if _, err := tx.Exec(ctx, fmt.Sprintf("grant execute on function %s.%s() to %s", pg.QuoteIdent(fs), pg.QuoteIdent(fn), quoteList(roles))); err != nil {
				return err
			}
		}
	}
	if len(roles) > 0 {
		if _, err := tx.Exec(ctx, "grant usage on schema "+pg.QuoteIdent(SchemaName(m.ID))+" to "+quoteList(roles)); err != nil {
			return err
		}
	}
	return nil
}

// exportRoles may call the exported functions of a plugin.
var exportRoles = []string{"anon", "authenticated", "service_role", "postgres"}

// lockFunctions takes EXECUTE on the plugin's functions away from PUBLIC, now
// and for functions the login creates later. Roles that get USAGE on the
// plugin schema (triggers, exports) then reach only the functions granted to
// them by name.
func lockFunctions(ctx context.Context, tx pgx.Tx, login, id string) error {
	schema := pg.QuoteIdent(SchemaName(id))
	var exists bool
	if err := tx.QueryRow(ctx, `select exists(select from pg_namespace where nspname = $1)`, SchemaName(id)).Scan(&exists); err != nil || !exists {
		return err
	}
	for _, q := range []string{
		"revoke execute on all routines in schema " + schema + " from public",
		"alter default privileges for role " + pg.QuoteIdent(login) + " in schema " + schema + " revoke execute on functions from public",
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// grantExports checks the exported functions of the manifest and grants them
// to the roles of the app: USAGE on the plugin schema, EXECUTE on exactly
// these functions. Each must be a SECURITY DEFINER function owned by the
// plugin login with a pinned search_path (extensions.plugin_export_problem).
func grantExports(ctx context.Context, tx pgx.Tx, m *Manifest) error {
	if len(m.Exports) == 0 {
		return nil
	}
	roles, err := existingRoles(ctx, tx, exportRoles)
	if err != nil || len(roles) == 0 {
		return err
	}
	var fns []string
	for i, e := range m.Exports {
		var sig, problem *string
		if err := tx.QueryRow(ctx, `select f::regprocedure::text, extensions.plugin_export_problem(f)
			from (select to_regprocedure($1)::oid as f) x where f is not null`, e).Scan(&sig, &problem); err != nil && err != pgx.ErrNoRows {
			return err
		}
		switch {
		case sig == nil:
			return refuse(400, "exports[%d]: function %s does not exist after the migrations; create it in a migration", i, e)
		case problem != nil:
			return refuse(400, "exports[%d]: %s %s: an exported function runs for the app's roles and must run with the plugin's "+
				"rights only (SECURITY DEFINER, owned by the plugin login, set search_path = %s, pg_temp)", i, e, *problem, SchemaName(m.ID))
		}
		fns = append(fns, *sig)
	}
	if _, err := tx.Exec(ctx, "grant usage on schema "+pg.QuoteIdent(SchemaName(m.ID))+" to "+quoteList(roles)); err != nil {
		return err
	}
	for _, f := range fns {
		if _, err := tx.Exec(ctx, "grant execute on function "+f+" to "+quoteList(roles)); err != nil {
			return err
		}
	}
	return nil
}

// setCron makes the cron jobs of the plugin match the manifest (none when
// off). A job runs as the plugin login: internal/cron reads the username.
func setCron(ctx context.Context, tx pgx.Tx, login string, m *Manifest, on bool) error {
	if _, err := tx.Exec(ctx, `delete from cron.job where starts_with(jobname, $1)`, CronPrefix(m.ID)); err != nil {
		return err
	}
	if !on || !m.hasPerm(PermCron) {
		return nil
	}
	for _, j := range m.Cron {
		if _, err := tx.Exec(ctx, `insert into cron.job (schedule, command, database, username, jobname, active)
			values ($1, $2, current_database(), $3, $4, true)`, j.Schedule, CronCommand(m.ID, j), login, CronName(m.ID, j.Name)); err != nil {
			return fmt.Errorf("cron job %s: %w", j.Name, err)
		}
	}
	return nil
}
