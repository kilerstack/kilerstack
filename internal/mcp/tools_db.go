package mcp

import (
	"context"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

func databaseTools() []*Tool {
	return []*Tool{
		{
			Name: "run_sql", Title: "Run SQL", Untrusted: true, AllowReadOnly: true, Destructive: true, Timeout: 5 * time.Minute,
			Description: "Run a SQL script on a project's database in ONE transaction. role=postgres is the admin; service_role, authenticated and anon test row level security (set user_id to act as one user). Returns rows (capped by limit) per statement. dry_run=true rolls everything back at the end. In read-only mode only SELECT/WITH/SHOW/EXPLAIN scripts run, and they are always rolled back.",
			Schema: schema(proj(P{
				"sql":     strMax("SQL script. Several statements are allowed.", 500_000),
				"role":    enumStr("Database role to run as. Default postgres.", "postgres", "service_role", "authenticated", "anon"),
				"user_id": P{"type": "string", "description": "UUID of a user, with role=authenticated, to run with that user's JWT claims (auth.uid())."},
				"limit":   integer("Rows kept per statement. Default 100.", 1, 5000),
				"dry_run": boolean("Roll the transaction back at the end: nothing is saved."),
			}), "project", "sql"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				sql := a.Str("sql")
				dry := a.Bool("dry_run")
				if e.ReadOnly {
					if err := checkReadOnlySQL(sql); err != nil {
						return nil, err
					}
					dry = true // second layer: nothing is saved even if the check missed something
				}
				body := map[string]any{"sql": sql, "limit": a.Int("limit", 100), "rollback": dry}
				if r := a.Str("role"); r != "" {
					body["role"] = r
				}
				if u := a.Str("user_id"); u != "" {
					body["user_id"] = u
				}
				var out map[string]any
				if err := e.admin(ctx, "POST", "/projects/"+esc(ref)+"/sql/exec", body, &out); err != nil {
					return nil, err
				}
				if !e.AllowSecrets {
					maskSQLResult(out)
				}
				ok, _ := out["ok"].(bool)
				return &Output{Value: out, IsError: !ok}, nil
			},
		},
		{
			Name: "push_migrations", Title: "Push migrations", Destructive: true, Timeout: 10 * time.Minute,
			Description: "Apply SQL migration files to a project, in the order given. Each file runs in one transaction and is recorded in supabase_migrations.schema_migrations; applied files are skipped. A file older than the newest applied version is refused unless include_all=true; versions applied on the server but missing from files come back in remote_only. Use dry_run=true first: it runs the pending files, lists every error and rolls back. Name files like 20240101000000_init.sql.",
			Schema: schema(proj(P{
				"files": P{"type": "array", "description": "Migration files in the order to apply.", "maxItems": 500, "items": objectOf("One migration file.", P{
					"name": P{"type": "string", "description": "File name ending in .sql, for example 20240101000000_create_notes.sql.", "pattern": `^[A-Za-z0-9._-]+\.sql$`},
					"sql":  strMax("The SQL text.", 5_000_000),
				}, "name", "sql")},
				"dry_run":     boolean("Run in a transaction, report all errors, roll back."),
				"include_all": boolean("Also apply files older than the newest applied version. Without it such a push is refused."),
			}), "project", "files"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var files []map[string]any
				for _, f := range a.List("files") {
					m, _ := f.(map[string]any)
					if path.Base(m["name"].(string)) != m["name"] {
						return nil, errf("file name %q must not contain a path", m["name"])
					}
					files = append(files, pick(m, "name", "sql"))
				}
				body := map[string]any{"files": files, "dry_run": a.Bool("dry_run"), "include_all": a.Bool("include_all")}
				var out map[string]any
				err = e.admin(ctx, "POST", "/projects/"+esc(ref)+"/db/push", body, &out)
				if ae, ok := asAPIError(err, 422); ok {
					// A failed file: the report says which file and why.
					return &Output{Text: string(ae.Body), IsError: true}, nil
				}
				if err != nil {
					return nil, err
				}
				return out, nil
			},
		},
		{
			Name: "list_migrations", Title: "List applied migrations", ReadOnly: true, Idempotent: true,
			Description: "List the migrations recorded in supabase_migrations.schema_migrations (version, name, statement count).",
			Schema:      schema(proj(nil), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/db/migrations", nil, &out)
			},
		},
		{
			Name: "import_from_postgres", Title: "Import from Supabase cloud / Postgres", OpenWorld: true, Destructive: true, Timeout: 30 * time.Minute,
			Description: "Copy auth users, the public schema, data and storage metadata from a Postgres database (for example Supabase cloud) into a project. Object files are not copied. dry_run=true (default) only reports what would happen. A real import needs confirm=true; clean=true replaces existing data and needs confirm_ref too. The source URL carries a password: it is masked in every result.",
			Schema: schema(proj(P{
				"source_url":  str("postgres:// URL of the source database."),
				"dry_run":     boolean("Only report. Default true."),
				"clean":       boolean("Replace existing data in the project (second pass at cutover)."),
				"confirm":     boolean("Must be true for a real import (dry_run=false)."),
				"confirm_ref": str("With clean=true: repeat the project ref."),
			}), "project", "source_url"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				src := a.Str("source_url")
				if !strings.HasPrefix(src, "postgres://") && !strings.HasPrefix(src, "postgresql://") {
					return nil, errf("source_url must start with postgres:// or postgresql://")
				}
				e.Mask.Add(src)
				e.Mask.Add(urlPassword(src))
				dry := a.BoolOr("dry_run", true)
				if !dry {
					if !a.Bool("confirm") {
						return nil, errf("a real import changes the project. Ask the user, then call again with confirm=true (or use dry_run=true).")
					}
					if a.Bool("clean") && a.Str("confirm_ref") != ref {
						return nil, errf("clean=true replaces data. Set confirm_ref=%q to confirm.", ref)
					}
				}
				body := map[string]any{"source_url": src, "dry_run": dry, "clean": a.Bool("clean")}
				var out map[string]any
				err = e.admin(ctx, "POST", "/projects/"+esc(ref)+"/db/import", body, &out)
				if ae, ok := asAPIError(err, 422); ok {
					return &Output{Text: string(ae.Body), IsError: true}, nil
				}
				if err != nil {
					return nil, err
				}
				return out, nil
			},
		},
		{
			Name: "list_cron_jobs", Title: "List cron jobs", ReadOnly: true, Idempotent: true, Untrusted: true,
			Description: "List the pg_cron jobs of a project with schedule, command, active flag, last run and next run.",
			Schema:      schema(proj(nil), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/cron/jobs", nil, &out)
			},
		},
		{
			Name: "set_cron_job_active", Title: "Enable or disable a cron job", Idempotent: true,
			Description: "Turn a cron job on or off. Get the job id from list_cron_jobs.",
			Schema:      schema(proj(P{"job_id": integer("Job id.", 1, 1<<53), "active": boolean("true to enable, false to disable.")}), "project", "job_id", "active"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.admin(ctx, "PUT", "/projects/"+esc(ref)+"/cron/jobs/"+strconv.Itoa(a.Int("job_id", 0)), map[string]any{"active": a.Bool("active")}, &out)
			},
		},
		{
			Name: "list_cron_runs", Title: "List cron job runs", ReadOnly: true, Idempotent: true, Untrusted: true,
			Description: "List recent runs of cron jobs (newest first) with status and messages.",
			Schema: schema(proj(P{
				"job_id": integer("Only this job.", 1, 1<<53),
				"status": enumStr("Only runs with this status.", "starting", "running", "succeeded", "failed"),
				"limit":  integer("Rows, default 50, max 500.", 1, 500),
				"before": integer("Paging: only runs with an id below this one (next_before of the last page).", 1, 1<<53),
			}), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/cron/runs", query(a, "job_id", "status", "limit", "before"), &out)
			},
		},
		{
			Name: "list_database_activity", Title: "List running queries", ReadOnly: true, Idempotent: true, Untrusted: true,
			Description: "Show the sessions and running queries of a project's database: state, wait, seconds, blockers. Use it to find a stuck query.",
			Schema:      schema(proj(nil), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/sql/activity", nil, &out)
			},
		},
		{
			Name: "cancel_database_query", Title: "Cancel a running query", Destructive: true,
			Description: "Cancel the query of a database session by its pid (from list_database_activity). terminate=true closes the whole session. Needs confirm=true.",
			Schema: schema(proj(P{
				"pid":       integer("Session pid.", 1, 1<<31-1),
				"terminate": boolean("Close the session instead of cancelling the query."),
				"confirm":   boolean("Must be true."),
			}), "project", "pid", "confirm"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				if err := confirmOnly(a, "cancel_database_query"); err != nil {
					return nil, err
				}
				var out any
				return out, e.admin(ctx, "POST", "/projects/"+esc(ref)+"/sql/activity/cancel",
					map[string]any{"pid": a.Int("pid", 0), "terminate": a.Bool("terminate")}, &out)
			},
		},
		{
			Name: "get_advisors", Title: "Security and performance advisors", ReadOnly: true, Idempotent: true, Untrusted: true,
			Description: "Run the advisor checks on a project (for example tables without row level security, missing indexes) and explain each finding.",
			Schema:      schema(proj(P{"kind": enumStr("Which checks.", "security", "performance")}), "project", "kind"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/advisors", url.Values{"kind": {a.Str("kind")}}, &out)
			},
		},
	}
}
