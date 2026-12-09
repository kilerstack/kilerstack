package dbadmin

// Advisor rules. Each rule is one SQL query on the project database. A query
// returns the columns entity, detail and fix (SQL that repairs the finding,
// may be NULL). $1 is the list of schemas the rules skip (system schemas).
// The rules follow the idea of the open-source Postgres linter "splinter",
// written from scratch for kilerstack.

// Levels of a finding.
const (
	LevelError = "ERROR"
	LevelWarn  = "WARN"
	LevelInfo  = "INFO"
)

// Categories of a rule.
const (
	CategorySecurity    = "SECURITY"
	CategoryPerformance = "PERFORMANCE"
)

type advisorRule struct {
	Name        string
	Level       string
	Category    string
	Title       string
	Description string // what the rule looks for
	Remediation string // how to fix it, in words
	SQL         string
}

var advisorRules = []advisorRule{
	// ---- security ----
	{
		Name: "rls_disabled_in_public", Level: LevelError, Category: CategorySecurity, Title: "RLS Disabled in Public",
		Description: "Detects tables in an exposed schema where row level security is off. The Data API serves these tables to anyone who holds the anon key, so every row can be read and changed.",
		Remediation: "Enable row level security on the table and add policies that name who may read and write. Without a policy the table answers with no rows.",
		SQL: `select n.nspname || '.' || c.relname as entity,
			'Table ' || n.nspname || '.' || c.relname || ' has row level security turned off. Anyone with the anon key can read and change its rows through the Data API.' as detail,
			'alter table ' || quote_ident(n.nspname) || '.' || quote_ident(c.relname) || ' enable row level security;' as fix
			from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where c.relkind in ('r','p') and not c.relrowsecurity and n.nspname <> all($1)
			  and not exists (select 1 from pg_depend d where d.objid = c.oid and d.deptype = 'e')
			  and (has_table_privilege('anon', c.oid, 'select, insert, update, delete')
			    or has_table_privilege('authenticated', c.oid, 'select, insert, update, delete'))`,
	},
	{
		Name: "rls_enabled_no_policy", Level: LevelInfo, Category: CategorySecurity, Title: "RLS Enabled, No Policy",
		Description: "Detects tables where row level security is on but no policy exists. The table is locked: the API roles can neither read nor write it.",
		Remediation: "Add a policy for the roles that need access. If the table is meant to be private, you can leave it as it is.",
		SQL: `select n.nspname || '.' || c.relname as entity,
			'Table ' || n.nspname || '.' || c.relname || ' has row level security on, but no policy. The API roles cannot read or write it.' as detail,
			'create policy "allow read" on ' || quote_ident(n.nspname) || '.' || quote_ident(c.relname) || ' for select to authenticated using (true);' as fix
			from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where c.relkind in ('r','p') and c.relrowsecurity and n.nspname <> all($1)
			  and not exists (select 1 from pg_policy po where po.polrelid = c.oid)
			  and not exists (select 1 from pg_depend d where d.objid = c.oid and d.deptype = 'e')`,
	},
	{
		Name: "security_definer_view", Level: LevelError, Category: CategorySecurity, Title: "Security Definer View",
		Description: "Detects views that run with the rights of their owner. A view like this ignores the row level security of the tables below it.",
		Remediation: "Set the view option security_invoker, so the view runs with the rights of the caller.",
		SQL: `select n.nspname || '.' || c.relname as entity,
			'View ' || n.nspname || '.' || c.relname || ' runs with the rights of its owner and skips row level security of the tables it reads.' as detail,
			'alter view ' || quote_ident(n.nspname) || '.' || quote_ident(c.relname) || ' set (security_invoker = true);' as fix
			from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where c.relkind = 'v' and n.nspname <> all($1)
			  and not exists (select 1 from unnest(coalesce(c.reloptions, '{}')) o where o in ('security_invoker=true', 'security_invoker=on', 'security_invoker=1'))
			  and (has_table_privilege('anon', c.oid, 'select') or has_table_privilege('authenticated', c.oid, 'select'))
			  and not exists (select 1 from pg_depend d where d.objid = c.oid and d.deptype = 'e')`,
	},
	{
		Name: "function_security_definer_exposed", Level: LevelWarn, Category: CategorySecurity, Title: "Public Can Execute SECURITY DEFINER Function",
		Description: "Detects SECURITY DEFINER functions in an exposed schema that the anon or authenticated role can run. The function runs with its owner's rights and is reachable as /rest/v1/rpc/<name>.",
		Remediation: "Revoke EXECUTE from the roles that must not call it, or switch the function to SECURITY INVOKER if the elevated rights are not needed.",
		SQL: `select p.oid::regprocedure::text as entity,
			'Function ' || p.oid::regprocedure::text || ' can be run by ' ||
			  case when has_function_privilege('anon', p.oid, 'execute') then 'the anon role' else 'signed-in users' end ||
			  ' as a SECURITY DEFINER function through /rest/v1/rpc/' || p.proname || '. Revoke EXECUTE, or switch to SECURITY INVOKER if this is not intended.' as detail,
			'revoke execute on function ' || p.oid::regprocedure::text || ' from public, anon, authenticated;' as fix
			from pg_proc p join pg_namespace n on n.oid = p.pronamespace
			where p.prosecdef and p.prokind = 'f' and n.nspname <> all($1)
			  and p.prorettype <> 'trigger'::regtype
			  and (has_function_privilege('anon', p.oid, 'execute') or has_function_privilege('authenticated', p.oid, 'execute'))
			  and not exists (select 1 from pg_depend d where d.objid = p.oid and d.deptype = 'e')`,
	},
	{
		Name: "function_search_path_mutable", Level: LevelWarn, Category: CategorySecurity, Title: "Function Search Path Mutable",
		Description: "Detects functions where the search_path is not fixed. A caller can change the search_path and make the function use other objects than you meant.",
		Remediation: "Set a fixed search_path on the function, for example an empty one, and write schema names in the body.",
		SQL: `select p.oid::regprocedure::text as entity,
			'Function ' || p.oid::regprocedure::text || ' has a mutable search_path. A caller can change it and make the function use other objects.' as detail,
			'alter ' || case p.prokind when 'p' then 'procedure' else 'function' end || ' ' || p.oid::regprocedure::text || ' set search_path = '''';' as fix
			from pg_proc p join pg_namespace n on n.oid = p.pronamespace
			where p.prokind in ('f','p') and n.nspname <> all($1)
			  and (p.proconfig is null or not exists (select 1 from unnest(p.proconfig) c where c like 'search_path=%'))
			  and not exists (select 1 from pg_depend d where d.objid = p.oid and d.deptype = 'e')`,
	},
	{
		Name: "rls_policy_always_true", Level: LevelWarn, Category: CategorySecurity, Title: "RLS Policy Always True",
		Description: "Detects policies for INSERT, UPDATE, DELETE or ALL whose condition is always true. Such a policy lets every role it names change every row.",
		Remediation: "Replace the condition with a check that ties the row to the user, for example (select auth.uid()) = user_id.",
		SQL: `select n.nspname || '.' || c.relname || ' (policy ' || po.polname || ')' as entity,
			'Policy "' || po.polname || '" on ' || n.nspname || '.' || c.relname || ' allows ' ||
			  case po.polcmd when 'a' then 'INSERT' when 'w' then 'UPDATE' when 'd' then 'DELETE' else 'every write' end ||
			  ' with a condition that is always true.' as detail,
			null::text as fix
			from pg_policy po join pg_class c on c.oid = po.polrelid join pg_namespace n on n.oid = c.relnamespace
			where po.polcmd <> 'r' and n.nspname <> all($1)
			  and (pg_get_expr(po.polqual, po.polrelid) = 'true' or pg_get_expr(po.polwithcheck, po.polrelid) = 'true')`,
	},
	{
		Name: "extension_in_public", Level: LevelWarn, Category: CategorySecurity, Title: "Extension in Public",
		Description: "Detects extensions installed in the public schema. Their functions become part of the Data API and mix with your own objects.",
		Remediation: "Move the extension to the extensions schema.",
		SQL: `select e.extname::text as entity,
			'Extension ' || e.extname || ' is installed in the public schema.' as detail,
			'alter extension ' || quote_ident(e.extname) || ' set schema extensions;' as fix
			from pg_extension e join pg_namespace n on n.oid = e.extnamespace
			where n.nspname = 'public' and e.extname <> 'plpgsql' and $1::text[] is not null`,
	},
	{
		Name: "public_schema_create", Level: LevelWarn, Category: CategorySecurity, Title: "Public Can Create in Schema",
		Description: "Detects API roles that may create objects in the public schema. A caller could add functions or tables there.",
		Remediation: "Revoke CREATE on the schema from the API roles.",
		SQL: `select 'schema public' as entity,
			'The anon or authenticated role may create objects in the public schema.' as detail,
			'revoke create on schema public from public, anon, authenticated;' as fix
			where $1::text[] is not null and (has_schema_privilege('anon', 'public', 'create') or has_schema_privilege('authenticated', 'public', 'create'))`,
	},
	{
		Name: "login_role_bypasses_rls", Level: LevelWarn, Category: CategorySecurity, Title: "Login Role Bypasses RLS",
		Description: "Detects roles that can sign in and are superuser or bypass row level security, other than the roles kilerstack manages.",
		Remediation: "Remove the attribute, or drop the role if nobody uses it.",
		SQL: `select r.rolname::text as entity,
			'Role ' || r.rolname || ' can sign in and ' || case when r.rolsuper then 'is a superuser.' else 'bypasses row level security.' end as detail,
			'alter role ' || quote_ident(r.rolname) || ' nosuperuser nobypassrls;' as fix
			from pg_roles r
			where $1::text[] is not null and r.rolcanlogin and (r.rolsuper or r.rolbypassrls) and r.rolname !~ '^pg_'
			  and r.rolname <> all(array['postgres','supabase_admin','supabase_auth_admin','supabase_storage_admin','supabase_realtime_admin','supabase_replication_admin','supabase_read_only_user','authenticator','dashboard_user','pgbouncer','supabase_functions_admin','supabase_etl_admin'])`,
	},

	// ---- performance ----
	{
		Name: "unindexed_foreign_keys", Level: LevelInfo, Category: CategoryPerformance, Title: "Unindexed Foreign Keys",
		Description: "Detects foreign keys without an index on the referencing columns. Deletes on the parent table and joins on the key scan the whole child table.",
		Remediation: "Create an index that starts with the foreign key columns.",
		SQL: `select n.nspname || '.' || c.relname || ' (' || con.conname || ')' as entity,
			'Foreign key ' || con.conname || ' on ' || n.nspname || '.' || c.relname || ' (' || cols.list || ') has no covering index.' as detail,
			'create index on ' || quote_ident(n.nspname) || '.' || quote_ident(c.relname) || ' (' || cols.list || ');' as fix
			from pg_constraint con join pg_class c on c.oid = con.conrelid join pg_namespace n on n.oid = c.relnamespace
			cross join lateral (select string_agg(quote_ident(a.attname), ', ' order by k.ord) as list
			   from unnest(con.conkey) with ordinality k(attnum, ord) join pg_attribute a on a.attrelid = con.conrelid and a.attnum = k.attnum) cols
			where con.contype = 'f' and n.nspname <> all($1)
			  and not exists (select 1 from pg_index i where i.indrelid = con.conrelid and i.indisvalid
			    and (string_to_array(i.indkey::text, ' ')::int2[])[1:cardinality(con.conkey)] @> con.conkey
			    and con.conkey @> (string_to_array(i.indkey::text, ' ')::int2[])[1:cardinality(con.conkey)])`,
	},
	{
		Name: "unused_index", Level: LevelInfo, Category: CategoryPerformance, Title: "Unused Index",
		Description: "Detects indexes that no query has used since the statistics were reset. An unused index slows writes and uses disk space.",
		Remediation: "Check that no rare query needs the index, then drop it.",
		SQL: `select s.schemaname || '.' || s.indexrelname as entity,
			'Index ' || s.indexrelname || ' on ' || s.schemaname || '.' || s.relname || ' (' || pg_size_pretty(pg_relation_size(s.indexrelid)) || ') has not been used.' as detail,
			'drop index ' || quote_ident(s.schemaname) || '.' || quote_ident(s.indexrelname) || ';' as fix
			from pg_stat_user_indexes s join pg_index i on i.indexrelid = s.indexrelid
			where s.idx_scan = 0 and not i.indisunique and not i.indisprimary and s.schemaname <> all($1)
			  and not exists (select 1 from pg_constraint k where k.conindid = s.indexrelid)`,
	},
	{
		Name: "duplicate_index", Level: LevelWarn, Category: CategoryPerformance, Title: "Duplicate Index",
		Description: "Detects two indexes on the same table with the same columns, order and condition. One of them is wasted work on every write.",
		Remediation: "Drop one of the two indexes.",
		SQL: `select s.nspname || '.' || ib.relname as entity,
			'Indexes ' || ia.relname || ' and ' || ib.relname || ' on ' || s.nspname || '.' || t.relname || ' are the same.' as detail,
			case when b.indisunique or b.indisprimary or exists (select 1 from pg_constraint k where k.conindid = b.indexrelid)
			     then null else 'drop index ' || quote_ident(s.nspname) || '.' || quote_ident(ib.relname) || ';' end as fix
			from pg_index a join pg_index b on a.indrelid = b.indrelid and a.indexrelid < b.indexrelid
			  and a.indkey = b.indkey and a.indclass = b.indclass and a.indcollation = b.indcollation and a.indoption = b.indoption
			  and coalesce(pg_get_expr(a.indpred, a.indrelid), '') = coalesce(pg_get_expr(b.indpred, b.indrelid), '')
			  and coalesce(pg_get_expr(a.indexprs, a.indrelid), '') = coalesce(pg_get_expr(b.indexprs, b.indrelid), '')
			join pg_class ia on ia.oid = a.indexrelid join pg_class ib on ib.oid = b.indexrelid
			join pg_class t on t.oid = a.indrelid join pg_namespace s on s.oid = t.relnamespace
			where s.nspname <> all($1)`,
	},
	{
		Name: "table_bloat", Level: LevelWarn, Category: CategoryPerformance, Title: "Dead Rows Need Vacuum",
		Description: "Detects tables where dead rows pile up (more than 1000 and more than 20% of the live rows). Autovacuum has not caught up.",
		Remediation: "Run VACUUM on the table. If it happens often, tune the autovacuum settings of the table.",
		SQL: `select s.schemaname || '.' || s.relname as entity,
			'Table ' || s.schemaname || '.' || s.relname || ' has ' || s.n_dead_tup || ' dead rows next to ' || s.n_live_tup || ' live rows.' as detail,
			'vacuum (analyze) ' || quote_ident(s.schemaname) || '.' || quote_ident(s.relname) || ';' as fix
			from pg_stat_user_tables s
			where s.n_dead_tup > 1000 and s.n_dead_tup > s.n_live_tup * 0.2 and s.schemaname <> all($1)`,
	},
	{
		Name: "no_primary_key", Level: LevelInfo, Category: CategoryPerformance, Title: "No Primary Key",
		Description: "Detects tables without a primary key. Such a table cannot be replicated well and rows are hard to address.",
		Remediation: "Add a primary key column or a unique key that identifies a row.",
		SQL: `select n.nspname || '.' || c.relname as entity,
			'Table ' || n.nspname || '.' || c.relname || ' has no primary key.' as detail,
			null::text as fix
			from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where c.relkind in ('r','p') and n.nspname <> all($1) and not c.relispartition
			  and not exists (select 1 from pg_constraint k where k.conrelid = c.oid and k.contype = 'p')
			  and not exists (select 1 from pg_depend d where d.objid = c.oid and d.deptype = 'e')`,
	},
	{
		Name: "auth_rls_initplan", Level: LevelWarn, Category: CategoryPerformance, Title: "Auth RLS Initialization Plan",
		Description: "Detects policies that call auth.uid(), auth.jwt() or auth.role() without a sub-select. Postgres then runs the call for every row instead of once per query.",
		Remediation: "Wrap the call in a sub-select: (select auth.uid()) instead of auth.uid().",
		SQL: `select n.nspname || '.' || c.relname || ' (policy ' || po.polname || ')' as entity,
			'Policy "' || po.polname || '" on ' || n.nspname || '.' || c.relname || ' calls an auth function for every row. Wrap it in (select ...) so it runs once.' as detail,
			null::text as fix
			from pg_policy po join pg_class c on c.oid = po.polrelid join pg_namespace n on n.oid = c.relnamespace
			cross join lateral (select coalesce(pg_get_expr(po.polqual, po.polrelid), '') || ' ' || coalesce(pg_get_expr(po.polwithcheck, po.polrelid), '') as e) x
			where n.nspname <> all($1) and x.e ~ 'auth\.(uid|jwt|role|email)\(\)' and x.e !~* '\(\s*select\s+auth\.'`,
	},
	{
		Name: "multiple_permissive_policies", Level: LevelWarn, Category: CategoryPerformance, Title: "Multiple Permissive Policies",
		Description: "Detects tables with more than one permissive policy for the same role and action. Postgres evaluates every one of them for each query.",
		Remediation: "Merge the policies into one policy with an OR condition.",
		SQL: `select n.nspname || '.' || c.relname as entity,
			'Table ' || n.nspname || '.' || c.relname || ' has several permissive policies that apply to the same role and action: ' || string_agg(distinct x.name, ', ') || '.' as detail,
			null::text as fix
			from (select p1.polrelid, p1.polname as name from pg_policy p1 join pg_policy p2 on p1.polrelid = p2.polrelid and p1.oid <> p2.oid
			        and p1.polpermissive and p2.polpermissive and (p1.polcmd = p2.polcmd or p1.polcmd = '*' or p2.polcmd = '*') and p1.polroles && p2.polroles) x
			join pg_class c on c.oid = x.polrelid join pg_namespace n on n.oid = c.relnamespace
			where n.nspname <> all($1) group by n.nspname, c.relname`,
	},
	{
		Name: "seq_scan_heavy", Level: LevelInfo, Category: CategoryPerformance, Title: "Sequential Scans on a Large Table",
		Description: "Detects larger tables that queries mostly read with sequential scans. An index on the filter column could help.",
		Remediation: "Find the slow queries in Query Performance and add an index for their filter columns.",
		SQL: `select s.schemaname || '.' || s.relname as entity,
			'Table ' || s.schemaname || '.' || s.relname || ' (about ' || s.n_live_tup || ' rows) had ' || s.seq_scan || ' sequential scans and ' || coalesce(s.idx_scan, 0) || ' index scans.' as detail,
			null::text as fix
			from pg_stat_user_tables s
			where s.n_live_tup > 10000 and s.seq_scan > 1000 and s.seq_scan > coalesce(s.idx_scan, 0) * 5 and s.schemaname <> all($1)`,
	},
}
