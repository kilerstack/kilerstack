package plugin

// Grants: kilerstack (superuser) turns the read: and write: permissions of a
// manifest into GRANTs to the plugin login, after the migrations. Before it
// grants, it revokes every right the login has outside its own schema, so a
// permission that the manifest no longer lists is gone (update, uninstall).
//
// A table can have row level security (auth.users has it on, with no
// policy). A grant alone would then give the plugin no rows, so each
// permission also gets a policy for the plugin login only:
// plugin_<_id>_select, _insert, _update, _delete.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// tableInfo is what grants need to know about a table of a permission.
type tableInfo struct {
	Exists    bool
	Table     bool // a table (policies apply), not a view
	Columns   map[string]bool
	Sequences []string // qualified, quoted names of sequences that columns of the table own
}

// grantStatements returns the GRANTs of the read: and write: permissions.
// Pure: the tests check the SQL.
func grantStatements(login string, perms []Permission, info map[string]tableInfo) []string {
	role := pg.QuoteIdent(login)
	var out []string
	usage, policies := map[string]bool{}, map[string]bool{}
	for _, p := range perms {
		if p.Kind != PermRead && p.Kind != PermWrite {
			continue
		}
		if !usage[p.Schema] {
			usage[p.Schema] = true
			out = append(out, "grant usage on schema "+pg.QuoteIdent(p.Schema)+" to "+role)
		}
		table := pg.QuoteIdent(p.Schema) + "." + pg.QuoteIdent(p.Table)
		cols := ""
		if p.Columns != nil {
			q := make([]string, len(p.Columns))
			for i, c := range p.Columns {
				q[i] = pg.QuoteIdent(c)
			}
			cols = " (" + strings.Join(q, ", ") + ")"
		}
		switch {
		case p.Kind == PermRead:
			out = append(out, "grant select"+cols+" on table "+table+" to "+role)
		case p.Columns == nil:
			out = append(out, "grant insert, update, delete on table "+table+" to "+role)
		default:
			// Columns: insert and update on them only; delete removes whole rows, so it is not given.
			out = append(out, "grant insert"+cols+", update"+cols+" on table "+table+" to "+role)
		}
		if p.Kind == PermWrite {
			for _, seq := range info[p.QualifiedTable()].Sequences {
				out = append(out, "grant usage on sequence "+seq+" to "+role)
			}
		}
		if !info[p.QualifiedTable()].Table {
			continue
		}
		cmds := []string{"select"}
		if p.Kind == PermWrite {
			cmds = []string{"insert", "update", "delete"}
			if p.Columns != nil {
				cmds = cmds[:2]
			}
		}
		for _, c := range cmds {
			name := policyName(login, c)
			if policies[table+" "+name] {
				continue
			}
			policies[table+" "+name] = true
			using := " using (true)"
			if c == "insert" {
				using = ""
			}
			check := ""
			if c == "insert" || c == "update" {
				check = " with check (true)"
			}
			out = append(out, "create policy "+pg.QuoteIdent(name)+" on "+table+" as permissive for "+c+" to "+role+using+check)
		}
	}
	return out
}

// policyName is the row policy of the plugin login for one command. The
// login name is unique per project; the id part keeps it readable.
func policyName(login, cmd string) string {
	_, id, _ := strings.Cut(login, "_pl_")
	return "plugin_" + id + "_" + cmd
}

// dropPolicies removes the row policies of the plugin from tables outside its schema.
func dropPolicies(ctx context.Context, tx pgx.Tx, login, ownSchema string) error {
	_, id, _ := strings.Cut(login, "_pl_")
	rows, err := tx.Query(ctx, `select format('%I on %I.%I', p.polname, n.nspname, c.relname)
		from pg_policy p join pg_class c on c.oid = p.polrelid join pg_namespace n on n.oid = c.relnamespace
		where n.nspname <> $2 and p.polname ~ ('^plugin_' || $1 || '_(select|insert|update|delete)$')`, id, ownSchema)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, p := range list {
		if _, err := tx.Exec(ctx, "drop policy if exists "+p); err != nil {
			return err
		}
	}
	return nil
}

// checkTables loads what the grants need and reports permissions on tables or
// columns that do not exist.
func checkTables(ctx context.Context, q pgx.Tx, perms []Permission) (map[string]tableInfo, error) {
	info := map[string]tableInfo{}
	for _, p := range perms {
		if p.Kind != PermRead && p.Kind != PermWrite {
			continue
		}
		key := p.QualifiedTable()
		ti, ok := info[key]
		if !ok {
			var err error
			if ti, err = loadTable(ctx, q, p.Schema, p.Table); err != nil {
				return nil, err
			}
			info[key] = ti
		}
		if !ti.Exists {
			return nil, fmt.Errorf("permission %s: table %s does not exist in this project (create it before you install the plugin)", p, key)
		}
		for _, c := range p.Columns {
			if !ti.Columns[c] {
				return nil, fmt.Errorf("permission %s: column %s.%s does not exist", p, key, c)
			}
		}
	}
	return info, nil
}

func loadTable(ctx context.Context, q pgx.Tx, schema, table string) (tableInfo, error) {
	ti := tableInfo{Columns: map[string]bool{}}
	var oid uint32
	err := q.QueryRow(ctx, `select c.oid, c.relkind in ('r', 'p') from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relname = $2 and c.relkind in ('r', 'p', 'v', 'm', 'f')`, schema, table).Scan(&oid, &ti.Table)
	if errors.Is(err, pgx.ErrNoRows) {
		return ti, nil
	}
	if err != nil {
		return ti, err
	}
	ti.Exists = true
	rows, err := q.Query(ctx, `select attname from pg_attribute where attrelid = $1 and attnum > 0 and not attisdropped`, oid)
	if err != nil {
		return ti, err
	}
	cols, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return ti, err
	}
	for _, c := range cols {
		ti.Columns[c] = true
	}
	rows, err = q.Query(ctx, `select format('%I.%I', sn.nspname, s.relname) from pg_depend d
		join pg_class s on s.oid = d.objid and s.relkind = 'S'
		join pg_namespace sn on sn.oid = s.relnamespace
		where d.classid = 'pg_class'::regclass and d.refclassid = 'pg_class'::regclass and d.refobjid = $1 and d.deptype in ('a', 'i')
		order by 1`, oid)
	if err != nil {
		return ti, err
	}
	ti.Sequences, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return ti, err
}

// revokeOutside removes every right of the login on objects outside its own
// schema: tables and columns, sequences, schemas, functions.
func revokeOutside(ctx context.Context, tx pgx.Tx, login, ownSchema string) error {
	rows, err := tx.Query(ctx, `with r as (select oid from pg_roles where rolname = $1)
		select case when c.relkind = 'S' then 'sequence ' else 'table ' end || format('%I.%I', n.nspname, c.relname)
		  from pg_class c join pg_namespace n on n.oid = c.relnamespace, r
		 where n.nspname <> $2
		   and (exists (select from aclexplode(c.relacl) a where a.grantee = r.oid)
		     or exists (select from pg_attribute at, aclexplode(at.attacl) a where at.attrelid = c.oid and a.grantee = r.oid))
		union all
		select 'schema ' || format('%I', n.nspname) from pg_namespace n, r
		 where n.nspname <> $2 and exists (select from aclexplode(n.nspacl) a where a.grantee = r.oid)
		union all
		select 'function ' || p.oid::regprocedure::text from pg_proc p join pg_namespace n on n.oid = p.pronamespace, r
		 where n.nspname <> $2 and exists (select from aclexplode(p.proacl) a where a.grantee = r.oid)`, login, ownSchema)
	if err != nil {
		return err
	}
	objs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, o := range objs {
		if _, err := tx.Exec(ctx, "revoke all on "+o+" from "+pg.QuoteIdent(login)); err != nil {
			return fmt.Errorf("revoke on %s: %w", o, err)
		}
	}
	return nil
}

// revokeAll removes every right and row policy of the login outside its schema.
func revokeAll(ctx context.Context, tx pgx.Tx, login, ownSchema string) error {
	if err := revokeOutside(ctx, tx, login, ownSchema); err != nil {
		return err
	}
	return dropPolicies(ctx, tx, login, ownSchema)
}

// applyGrants revokes the old rights of the login and grants the manifest's.
// It runs in the caller's transaction (superuser, project database).
func applyGrants(ctx context.Context, tx pgx.Tx, login, ownSchema string, perms []Permission) error {
	info, err := checkTables(ctx, tx, perms)
	if err != nil {
		return err
	}
	if err := revokeAll(ctx, tx, login, ownSchema); err != nil {
		return err
	}
	for _, q := range grantStatements(login, perms, info) {
		if _, err := tx.Exec(ctx, q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return nil
}

// Grant is one right the plugin login really has outside its own schema, as
// the database reports it (the Permissions tab of the panel shows it).
type Grant struct {
	Object     string   `json:"object"` // schema.name
	Kind       string   `json:"kind"`   // table, view, sequence, schema
	Privileges []string `json:"privileges"`
	Columns    []string `json:"columns,omitempty"` // column grants: which columns
}

// grantsOf reads the rights of the plugin login outside its schema from the
// catalogs: schema USAGE, table and sequence rights, column rights.
func (s *Service) grantsOf(ctx context.Context, p *project.Project, id string) ([]Grant, error) {
	login, own := LoginName(p.DBName, id), SchemaName(id)
	out := []Grant{}
	err := s.withAdmin(ctx, p, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `select exists(select from pg_roles where rolname = $1)`, login).Scan(&exists); err != nil || !exists {
			return err
		}
		rows, err := tx.Query(ctx, `
with r as (select oid from pg_roles where rolname = $1)
select n.nspname, 'schema', array_agg(a.privilege_type order by a.privilege_type), null::text[]
  from pg_namespace n, aclexplode(n.nspacl) a, r
 where a.grantee = r.oid and n.nspname <> $2 group by n.nspname
union all
select n.nspname || '.' || c.relname,
       case c.relkind when 'S' then 'sequence' when 'v' then 'view' when 'm' then 'view' else 'table' end,
       array_agg(a.privilege_type order by a.privilege_type), null
  from pg_class c join pg_namespace n on n.oid = c.relnamespace, aclexplode(c.relacl) a, r
 where a.grantee = r.oid and n.nspname <> $2 group by n.nspname, c.relname, c.relkind
union all
select n.nspname || '.' || c.relname, 'columns', array_agg(distinct a.privilege_type), array_agg(distinct att.attname::text)
  from pg_attribute att join pg_class c on c.oid = att.attrelid join pg_namespace n on n.oid = c.relnamespace,
       aclexplode(att.attacl) a, r
 where a.grantee = r.oid and n.nspname <> $2 and att.attnum > 0 and not att.attisdropped group by n.nspname, c.relname
order by 1, 2`, login, own)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var g Grant
			if err := rows.Scan(&g.Object, &g.Kind, &g.Privileges, &g.Columns); err != nil {
				return err
			}
			out = append(out, g)
		}
		return rows.Err()
	})
	return out, err
}
