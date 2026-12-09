package migrate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/bootstrap"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// ImportOptions tunes Import.
type ImportOptions struct {
	// SourceURL is a postgres:// URL of the Supabase cloud database. The
	// Postgres container of the instance must be able to reach it.
	SourceURL string `json:"source_url"`
	// DryRun reads the source and the project, checks that the public schema
	// restores into a scratch database, and reports. It changes nothing in the
	// project.
	DryRun bool `json:"dry_run"`
	// Clean replaces existing data: public objects are dropped and the copied
	// auth tables are truncated first. Use it for a second pass at cutover.
	Clean bool `json:"clean"`
}

// ExtReport tells what happens to one source extension.
type ExtReport struct {
	Name   string `json:"name"`
	Schema string `json:"schema"`
	// Action: present, install, shim (pg_cron, pg_net) or unavailable.
	Action string `json:"action"`
}

// TableReport is the column mapping and row count of one copied table.
type TableReport struct {
	Table        string   `json:"table"`
	SourceRows   int64    `json:"source_rows"`
	Copied       int64    `json:"copied"` // rows inserted (0 in a dry run)
	SourceOnly   []string `json:"source_only_columns,omitempty"`
	SourceOnlyNN []string `json:"source_only_columns_with_data,omitempty"`
	TargetOnly   []string `json:"target_only_columns,omitempty"`
	TypeDiff     []string `json:"type_differences,omitempty"`
	Problems     []string `json:"problems,omitempty"`
}

// ImportReport is the outcome of Import.
type ImportReport struct {
	DryRun         bool          `json:"dry_run"`
	SourceVersion  string        `json:"source_version"`
	Extensions     []ExtReport   `json:"extensions"`
	PublicTables   int           `json:"public_tables"`
	Schemas        []string      `json:"schemas"` // dumped schemas: public and user schemas
	Realtime       []string      `json:"realtime_tables,omitempty"`
	Auth           []TableReport `json:"auth"`
	AuthNotCopied  []string      `json:"auth_not_copied,omitempty"`
	AuthTriggers   []string      `json:"auth_triggers,omitempty"`
	Storage        []TableReport `json:"storage,omitempty"`
	StoragePolicy  int           `json:"storage_policies"`
	CronJobs       int           `json:"cron_jobs"`
	CronJobNames   []string      `json:"cron_job_names,omitempty"`
	CronCopied     bool          `json:"cron_copied"`
	MigrationsRows int64         `json:"schema_migrations_rows"`
	SchemaCheck    []string      `json:"schema_check_errors,omitempty"`
	SchemaChecked  bool          `json:"schema_checked"`
	PublicRestored bool          `json:"public_restored"`
	Warnings       []string      `json:"warnings,omitempty"`
	// Errors block the import. A dry run lists them without stopping.
	Errors []string `json:"errors,omitempty"`
	Steps  []string `json:"steps,omitempty"`
}

// authTables are copied in this order (parents first).
var authTables = []string{"users", "identities", "sessions", "refresh_tokens", "mfa_factors", "mfa_challenges", "mfa_amr_claims"}

// authOtherTables are looked at, reported when they hold rows, and not copied.
var authOtherTables = []string{"sso_providers", "sso_domains", "saml_providers", "oauth_clients", "oauth_authorizations", "oauth_consents", "webauthn_credentials", "mfa_recovery_codes", "scim_tokens"}

var storageTables = []string{"buckets", "objects"}

// systemSchemas belong to Supabase itself or to the image. Every other schema
// with objects is a user schema: it is dumped together with public.
var systemSchemas = []string{"auth", "storage", "extensions", "graphql", "graphql_public", "realtime", "vault",
	"supabase_migrations", "pgsodium", "pgsodium_masks", "supabase_functions", "net", "cron", "_realtime",
	"pgbouncer", "pgtle", "_analytics", "supabase_vault", "topology", "tiger", "tiger_data"}

var systemSchemasLit = "array[" + func() string {
	var l []string
	for _, x := range systemSchemas {
		l = append(l, pg.QuoteLiteral(x))
	}
	return strings.Join(l, ",")
}() + "]"

// builtinExt never needs an install step: the image ships them in every project DB, or they are
// cloud internals that the project cannot use.
var builtinExt = map[string]bool{
	"plpgsql": true, "pg_stat_statements": true, "pgcrypto": true, "uuid-ossp": true, "supabase_vault": true,
	"pg_graphql": true, "pgsodium": true, "pgjwt": true, "supautils": true, "pgaudit": true, "pg_stat_monitor": true,
}

type importer struct {
	schemas []string // public plus the user schemas that pg_dump moves
	a       *app.App
	p       *project.Project
	opt     ImportOptions
	src     *source
	rep     *ImportReport
}

func (im *importer) step(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	im.rep.Steps = append(im.rep.Steps, line)
	im.a.Log.Info("db import", "ref", im.p.Ref, "step", line)
}

func (im *importer) warn(format string, args ...any) {
	im.rep.Warnings = append(im.rep.Warnings, fmt.Sprintf(format, args...))
}

func (im *importer) fail(format string, args ...any) {
	im.rep.Errors = append(im.rep.Errors, fmt.Sprintf(format, args...))
}

// Import moves a Supabase cloud database into a project: extensions, the
// public schema (pg_dump/pg_restore inside the Postgres container), the auth
// tables (users, identities, sessions, refresh tokens, MFA), storage metadata
// and policies, cron.job rows and the migration history. Passwords and refresh
// tokens move as they are, so a project opened with the same JWT secret keeps
// every user signed in.
//
// The returned report is never nil. A non-nil error means the import stopped;
// the report then holds the steps done so far.
func Import(ctx context.Context, a *app.App, p *project.Project, opt ImportOptions) (*ImportReport, error) {
	rep := &ImportReport{DryRun: opt.DryRun}
	if !strings.HasPrefix(opt.SourceURL, "postgres://") && !strings.HasPrefix(opt.SourceURL, "postgresql://") {
		return rep, errors.New("source_url must be a postgres:// URL")
	}
	im := &importer{a: a, p: p, opt: opt, rep: rep,
		src: &source{docker: a.Cfg.DockerBin, container: a.Cfg.DBHost(), url: opt.SourceURL}}
	err := im.run(ctx)
	if err == nil && len(rep.Errors) > 0 && !opt.DryRun {
		err = fmt.Errorf("import finished with %d error(s); see the report", len(rep.Errors))
	}
	return rep, err
}

func (im *importer) run(ctx context.Context) error {
	rep := im.rep
	tgt, err := im.a.Manager.AdminConn(ctx, im.p.DBName)
	if err != nil {
		return fmt.Errorf("connect to project DB: %w", err)
	}
	defer tgt.Close(context.WithoutCancel(ctx))

	// ---- read the source ----
	im.step("reading the source database")
	var info struct {
		Version       string   `json:"version"`
		PublicTables  int      `json:"public_tables"`
		HasCron       bool     `json:"has_cron"`
		HasStorage    bool     `json:"has_storage"`
		HasMigrations bool     `json:"has_migrations"`
		Schemas       []string `json:"schemas"`
		Extensions    []struct {
			Name    string `json:"name"`
			Schema  string `json:"schema"`
			Version string `json:"version"`
		} `json:"extensions"`
	}
	if err := im.src.queryJSON(ctx, `select json_build_object(
  'version', current_setting('server_version'),
  'public_tables', (select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
                    where n.nspname = 'public' and c.relkind in ('r','p')),
  'has_cron', to_regclass('cron.job') is not null,
  'has_storage', to_regclass('storage.objects') is not null and to_regclass('storage.buckets') is not null,
  'has_migrations', to_regclass('supabase_migrations.schema_migrations') is not null,
  'schemas', (select coalesce(json_agg(n.nspname order by n.nspname), '[]') from pg_namespace n
              where n.nspname !~ '^pg_' and n.nspname <> 'information_schema' and n.nspname <> 'public'
                and n.nspname <> all(`+systemSchemasLit+`)
                and (exists (select 1 from pg_class c where c.relnamespace = n.oid)
                  or exists (select 1 from pg_proc p where p.pronamespace = n.oid))),
  'extensions', (select coalesce(json_agg(json_build_object('name', e.extname, 'schema', n.nspname, 'version', e.extversion)), '[]')
                 from pg_extension e join pg_namespace n on n.oid = e.extnamespace)
)`, &info); err != nil {
		return err
	}
	rep.SourceVersion = info.Version
	im.schemas = append([]string{"public"}, info.Schemas...)
	rep.Schemas = im.schemas
	rep.PublicTables = info.PublicTables
	im.step("source is PostgreSQL %s with %d public tables", info.Version, info.PublicTables)

	// ---- the project ----
	var targetPublic int
	if err := tgt.QueryRow(ctx, `select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r','p','v','m','f')`).Scan(&targetPublic); err != nil {
		return err
	}
	if targetPublic > 0 && !im.opt.Clean {
		im.fail("the project already has %d object(s) in schema public; pass --clean to replace them", targetPublic)
		if !im.opt.DryRun {
			return nil
		}
	}

	// ---- extensions ----
	avail := map[string]bool{}
	installed := map[string]bool{}
	rows, err := tgt.Query(ctx, `select name, installed_version is not null from pg_available_extensions`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		var inst bool
		if err := rows.Scan(&n, &inst); err != nil {
			rows.Close()
			return err
		}
		avail[n], installed[n] = true, inst
	}
	rows.Close()
	var toInstall []ExtReport
	for _, e := range info.Extensions {
		r := ExtReport{Name: e.Name, Schema: e.Schema}
		switch {
		case e.Name == "pg_cron" || e.Name == "pg_net":
			r.Action = "shim"
		case installed[e.Name] || builtinExt[e.Name]:
			r.Action = "present"
		case avail[e.Name]:
			r.Action = "install"
			toInstall = append(toInstall, r)
		default:
			r.Action = "unavailable"
			im.warn("extension %s is not available in this Postgres image; objects that use it will fail to restore", e.Name)
		}
		rep.Extensions = append(rep.Extensions, r)
	}
	if !im.opt.DryRun {
		// pg_restore runs as role postgres; the database must belong to it.
		if err := ensureOwner(ctx, tgt, im.p.DBName); err != nil {
			return err
		}
		if err := im.installExtensions(ctx, tgt, toInstall); err != nil {
			return err
		}
	}

	// ---- auth: column mapping and counts ----
	if err := im.planAuth(ctx, tgt); err != nil {
		return err
	}
	if im.opt.DryRun {
		if err := im.planOptional(ctx, tgt, info.HasStorage, info.HasCron); err != nil {
			return err
		}
		im.schemaCheck(ctx, toInstall)
		return nil
	}
	for _, t := range rep.Auth {
		if len(t.Problems) > 0 {
			im.fail("auth.%s: %s", t.Table, strings.Join(t.Problems, "; "))
		}
	}
	if len(rep.Errors) > 0 {
		return nil
	}

	// ---- copy auth ----
	if err := im.copyAuth(ctx, tgt); err != nil {
		return err
	}

	// ---- public schema ----
	if im.opt.Clean {
		if err := im.dropUserAuthTriggers(ctx, tgt); err != nil {
			return err
		}
	}
	if err := im.restorePublic(ctx); err != nil {
		return err
	}

	// ---- triggers, storage, cron, history ----
	if err := im.copyRest(ctx, tgt, info.HasStorage, info.HasCron, info.HasMigrations); err != nil {
		return err
	}
	if err := im.copyPublication(ctx, tgt); err != nil {
		return err
	}
	if _, err := tgt.Exec(ctx, `notify pgrst, 'reload schema'`); err != nil {
		return err
	}
	im.step("done")
	return nil
}

func (im *importer) installExtensions(ctx context.Context, conn *pgx.Conn, exts []ExtReport) error {
	for _, e := range exts {
		schema := e.Schema
		var ok bool
		if err := conn.QueryRow(ctx, `select exists(select 1 from pg_namespace where nspname = $1)`, schema).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			schema = "extensions"
		}
		im.step("installing extension %s in schema %s", e.Name, schema)
		if _, err := conn.Exec(ctx, "create extension if not exists "+pg.QuoteIdent(e.Name)+" with schema "+pg.QuoteIdent(schema)); err != nil {
			im.fail("extension %s: %v", e.Name, err)
		}
	}
	return nil
}

// planAuth compares the auth tables of both sides and counts rows.
func (im *importer) planAuth(ctx context.Context, tgt *pgx.Conn) error {
	all := append(append([]string{}, authTables...), authOtherTables...)
	srcCols, err := im.src.columns(ctx, "auth", all)
	if err != nil {
		return err
	}
	tgtCols, err := targetColumns(ctx, tgt, "auth", all)
	if err != nil {
		return err
	}
	if len(srcCols["users"]) == 0 {
		im.fail("the source has no auth.users table")
		return nil
	}
	for _, t := range authTables {
		sc := srcCols[t]
		if len(sc) == 0 {
			continue // an older GoTrue may not have this table
		}
		tr := TableReport{Table: t}
		tc := tgtCols[t]
		if len(tc) == 0 {
			tr.Problems = append(tr.Problems, "the project has no such table")
			im.rep.Auth = append(im.rep.Auth, tr)
			continue
		}
		m := mapColumns(sc, tc)
		tr.SourceOnly, tr.TargetOnly, tr.TypeDiff = m.SourceOnly, m.TargetOnly, m.TypeDiff
		if len(m.Missing) > 0 {
			tr.Problems = append(tr.Problems, "required project columns have no source column: "+strings.Join(m.Missing, ", "))
		}
		var n int64
		if err := im.src.queryJSON(ctx, `select count(*) from auth.`+pg.QuoteIdent(t), &n); err != nil {
			return err
		}
		tr.SourceRows = n
		for _, c := range m.SourceOnly {
			var nn int64
			if err := im.src.queryJSON(ctx, fmt.Sprintf(`select count(%s) from auth.%s`, pg.QuoteIdent(c), pg.QuoteIdent(t)), &nn); err != nil {
				return err
			}
			if nn > 0 {
				tr.SourceOnlyNN = append(tr.SourceOnlyNN, fmt.Sprintf("%s (%d rows)", c, nn))
			}
		}
		if len(tr.SourceOnlyNN) > 0 {
			im.warn("auth.%s: source columns without a project column hold data and are dropped: %s", t, strings.Join(tr.SourceOnlyNN, ", "))
		}
		im.rep.Auth = append(im.rep.Auth, tr)
	}
	for _, t := range authOtherTables {
		if len(srcCols[t]) == 0 {
			continue
		}
		var n int64
		if err := im.src.queryJSON(ctx, `select count(*) from auth.`+pg.QuoteIdent(t), &n); err != nil {
			return err
		}
		if n > 0 {
			im.rep.AuthNotCopied = append(im.rep.AuthNotCopied, fmt.Sprintf("auth.%s (%d rows)", t, n))
		}
	}
	if len(im.rep.AuthNotCopied) > 0 {
		im.warn("these auth tables hold data and are not migrated: %s", strings.Join(im.rep.AuthNotCopied, ", "))
	}
	var trig []struct {
		Table string `json:"table"`
		Name  string `json:"name"`
	}
	if err := im.src.queryJSON(ctx, authTriggersSQL, &trig); err != nil {
		return err
	}
	for _, t := range trig {
		im.rep.AuthTriggers = append(im.rep.AuthTriggers, "auth."+t.Table+": "+t.Name)
	}
	return nil
}

const authTriggersSQL = `select coalesce(json_agg(json_build_object('table', c.relname, 'name', t.tgname, 'def', pg_get_triggerdef(t.oid)) order by c.relname, t.tgname), '[]')
from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace
where n.nspname = 'auth' and not t.tgisinternal`

// planOptional reports storage metadata and cron jobs in a dry run.
func (im *importer) planOptional(ctx context.Context, tgt *pgx.Conn, hasStorage, hasCron bool) error {
	if hasStorage {
		var n int
		if err := im.src.queryJSON(ctx, `select count(*) from pg_policies where schemaname = 'storage'`, &n); err != nil {
			return err
		}
		im.rep.StoragePolicy = n
		for _, t := range storageTables {
			var rows int64
			if err := im.src.queryJSON(ctx, `select count(*) from storage.`+pg.QuoteIdent(t), &rows); err != nil {
				return err
			}
			im.rep.Storage = append(im.rep.Storage, TableReport{Table: t, SourceRows: rows})
		}
		var have bool
		if err := tgt.QueryRow(ctx, `select to_regclass('storage.objects') is not null and to_regclass('storage.buckets') is not null`).Scan(&have); err != nil {
			return err
		}
		if !have {
			im.warn("the project DB has no storage.buckets/objects yet; storage metadata would not be copied")
		}
		im.warn("storage object files are not copied; only metadata and policies move")
	}
	if hasCron {
		if err := im.readCron(ctx); err != nil {
			return err
		}
		var have bool
		if err := tgt.QueryRow(ctx, `select to_regclass('cron.job') is not null`).Scan(&have); err != nil {
			return err
		}
		if !have && im.rep.CronJobs > 0 {
			im.warn("the project DB has no cron.job table (cron shim missing); %d job(s) would not be copied", im.rep.CronJobs)
		}
	}
	return nil
}

func (im *importer) readCron(ctx context.Context) error {
	var names []string
	if err := im.src.queryJSON(ctx, `select coalesce(json_agg(coalesce(jobname, 'job ' || jobid::text) order by jobid), '[]') from cron.job`, &names); err != nil {
		return err
	}
	im.rep.CronJobs = len(names)
	im.rep.CronJobNames = names
	return nil
}

// copyAuth copies the auth tables in one transaction. Triggers and foreign
// keys are off during the copy (session_replication_role = replica).
func (im *importer) copyAuth(ctx context.Context, tgt *pgx.Conn) error {
	im.step("copying auth tables")
	tx, err := tgt.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, "set local session_replication_role = replica"); err != nil {
		return err
	}
	srcCols, err := im.src.columns(ctx, "auth", authTables)
	if err != nil {
		return err
	}
	tgtCols, err := targetColumns(ctx, tx, "auth", authTables)
	if err != nil {
		return err
	}
	if im.opt.Clean {
		if _, err := tx.Exec(ctx, "truncate auth.users, auth.identities, auth.sessions, auth.refresh_tokens, auth.mfa_factors, auth.mfa_challenges, auth.mfa_amr_claims cascade"); err != nil {
			return fmt.Errorf("truncate auth tables: %w", err)
		}
	}
	for i := range im.rep.Auth {
		t := &im.rep.Auth[i]
		m := mapColumns(srcCols[t.Table], tgtCols[t.Table])
		read, ins, err := im.src.copyTable(ctx, tx, "auth", t.Table, m.Common)
		if err != nil {
			return err
		}
		t.SourceRows, t.Copied = read, ins
		im.step("auth.%s: %d rows read, %d inserted", t.Table, read, ins)
	}
	return tx.Commit(ctx)
}

// restorePublic dumps schema public from the source and restores it into the
// project, both inside the Postgres container.
func (im *importer) restorePublic(ctx context.Context) error {
	docker, ctr := im.a.Cfg.DockerBin, im.a.Cfg.DBHost()
	file := "/tmp/gb-import-" + im.p.Ref + ".dump"
	defer func() {
		_, _, _ = containerExec(context.WithoutCancel(ctx), docker, ctr, "rm", "-f", file)
	}()
	im.step("dumping schemas %s from the source (pg_dump)", strings.Join(im.schemas, ", "))
	if err := im.src.dump(ctx, file, false, im.schemas...); err != nil {
		return err
	}
	im.step("restoring schemas into %s (pg_restore)", im.p.DBName)
	args := []string{"pg_restore", "-U", "supabase_admin", "-d", im.p.DBName, "--no-owner", "--role=postgres"}
	if im.opt.Clean {
		args = append(args, "--clean", "--if-exists")
	}
	args = append(args, file)
	_, stderr, err := containerExec(ctx, docker, ctr, args...)
	errs, ignored := restoreErrors(stderr)
	if err != nil && len(errs) == 0 && len(ignored) == 0 {
		errs = []string{strings.TrimSpace(stderr + " " + err.Error())}
	}
	if len(ignored) > 0 {
		im.warn("pg_restore skipped %d statement(s) that the project already has (default privileges)", len(ignored))
	}
	for _, e := range errs {
		im.fail("pg_restore: %s", e)
	}
	im.rep.PublicRestored = len(errs) == 0
	return nil
}

// restoreErrors splits the "pg_restore: error:" lines of stderr into real
// errors and ignorable ones. Ignorable: schema public exists already, and
// "permission denied to change default privileges" (a cloud dump repeats
// ALTER DEFAULT PRIVILEGES FOR ROLE supabase_admin; the project database has
// the same defaults from the image already).
func restoreErrors(stderr string) (errs, ignored []string) {
	lines := strings.Split(stderr, "\n")
	for i, l := range lines {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "pg_restore: error:") {
			continue
		}
		msg := strings.TrimSpace(strings.TrimPrefix(l, "pg_restore: error:"))
		msg = strings.TrimPrefix(msg, "could not execute query: ")
		// pg_restore prints the failing command on the next line.
		if i+1 < len(lines) && strings.HasPrefix(lines[i+1], "Command was: ") {
			msg += " | " + oneLine(strings.TrimPrefix(lines[i+1], "Command was: "), 120)
		}
		if strings.Contains(msg, `schema "public" already exists`) || strings.Contains(msg, "permission denied to change default privileges") {
			ignored = append(ignored, msg)
			continue
		}
		errs = append(errs, msg)
	}
	return errs, ignored
}

// copyRest recreates triggers on auth tables, storage metadata and policies,
// cron jobs and the migration history, in one transaction.
func (im *importer) copyRest(ctx context.Context, tgt *pgx.Conn, hasStorage, hasCron, hasMigrations bool) error {
	tx, err := tgt.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, "set local session_replication_role = replica"); err != nil {
		return err
	}

	// Storage metadata.
	if hasStorage {
		im.step("copying storage metadata")
		var have bool
		if err := tx.QueryRow(ctx, `select to_regclass('storage.objects') is not null and to_regclass('storage.buckets') is not null`).Scan(&have); err != nil {
			return err
		}
		if !have {
			im.warn("the project DB has no storage.buckets/objects; storage metadata was not copied")
		} else if err := im.copyStorage(ctx, tx); err != nil {
			return err
		}
	}
	// Cron jobs.
	if hasCron {
		if err := im.readCron(ctx); err != nil {
			return err
		}
		var have bool
		if err := tx.QueryRow(ctx, `select to_regclass('cron.job') is not null`).Scan(&have); err != nil {
			return err
		}
		switch {
		case im.rep.CronJobs == 0:
		case !have:
			im.warn("the project DB has no cron.job table (cron shim missing); %d cron job(s) were not copied: %s",
				im.rep.CronJobs, strings.Join(im.rep.CronJobNames, ", "))
		default:
			cols, err := im.src.columns(ctx, "cron", []string{"job"})
			if err != nil {
				return err
			}
			tc, err := targetColumns(ctx, tx, "cron", []string{"job"})
			if err != nil {
				return err
			}
			m := mapColumns(cols["job"], tc["job"])
			_, ins, err := im.src.copyTable(ctx, tx, "cron", "job", m.Common)
			if err != nil {
				return err
			}
			im.rep.CronCopied = true
			im.step("cron.job: %d inserted", ins)
		}
	}
	// Migration history, so that "db push" does not run old files again.
	if hasMigrations {
		var have bool
		if err := tx.QueryRow(ctx, `select to_regclass('supabase_migrations.schema_migrations') is not null`).Scan(&have); err != nil {
			return err
		}
		if have {
			cols, err := im.src.columns(ctx, "supabase_migrations", []string{"schema_migrations"})
			if err != nil {
				return err
			}
			tc, err := targetColumns(ctx, tx, "supabase_migrations", []string{"schema_migrations"})
			if err != nil {
				return err
			}
			m := mapColumns(cols["schema_migrations"], tc["schema_migrations"])
			if len(m.Common) > 0 {
				_, ins, err := im.src.copyTable(ctx, tx, "supabase_migrations", "schema_migrations", m.Common)
				if err != nil {
					return err
				}
				im.rep.MigrationsRows = ins
				im.step("supabase_migrations.schema_migrations: %d inserted", ins)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}

	// Triggers on auth tables (for example "on auth.users insert, create a
	// profile") are not part of schema public, so pg_dump -n public lacks
	// them. They run after the data copy, so they do not fire for old users.
	var trig []struct {
		Table string `json:"table"`
		Name  string `json:"name"`
		Def   string `json:"def"`
	}
	if err := im.src.queryJSON(ctx, authTriggersSQL, &trig); err != nil {
		return err
	}
	for _, t := range trig {
		var exists bool
		if err := tgt.QueryRow(ctx, `select exists(select 1 from pg_trigger where tgname = $1 and tgrelid = to_regclass($2))`,
			t.Name, "auth."+pg.QuoteIdent(t.Table)).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		im.step("creating trigger %s on auth.%s", t.Name, t.Table)
		if _, err := tgt.Exec(ctx, t.Def); err != nil {
			im.fail("trigger %s on auth.%s: %v", t.Name, t.Table, err)
		}
	}
	return nil
}

func (im *importer) copyStorage(ctx context.Context, tx pgx.Tx) error {
	srcCols, err := im.src.columns(ctx, "storage", storageTables)
	if err != nil {
		return err
	}
	tgtCols, err := targetColumns(ctx, tx, "storage", storageTables)
	if err != nil {
		return err
	}
	if im.opt.Clean {
		if _, err := tx.Exec(ctx, "truncate storage.objects, storage.buckets cascade"); err != nil {
			return err
		}
	}
	for _, t := range storageTables {
		m := mapColumns(srcCols[t], tgtCols[t])
		tr := TableReport{Table: t, SourceOnly: m.SourceOnly, TargetOnly: m.TargetOnly, TypeDiff: m.TypeDiff}
		if len(m.Missing) > 0 {
			im.fail("storage.%s: required project columns have no source column: %s", t, strings.Join(m.Missing, ", "))
			continue
		}
		read, ins, err := im.src.copyTable(ctx, tx, "storage", t, m.Common)
		if err != nil {
			return err
		}
		tr.SourceRows, tr.Copied = read, ins
		im.rep.Storage = append(im.rep.Storage, tr)
		im.step("storage.%s: %d rows read, %d inserted", t, read, ins)
	}
	im.warn("storage object files are not copied; only metadata and policies moved")

	// Policies on storage tables (bucket access rules).
	var pols []struct {
		Table      string   `json:"table"`
		Name       string   `json:"name"`
		Permissive string   `json:"permissive"`
		Roles      []string `json:"roles"`
		Cmd        string   `json:"cmd"`
		Qual       *string  `json:"qual"`
		WithCheck  *string  `json:"with_check"`
	}
	if err := im.src.queryJSON(ctx, `select coalesce(json_agg(json_build_object('table', tablename, 'name', policyname,
  'permissive', permissive, 'roles', roles, 'cmd', cmd, 'qual', qual, 'with_check', with_check) order by tablename, policyname), '[]')
from pg_policies where schemaname = 'storage'`, &pols); err != nil {
		return err
	}
	for _, p := range pols {
		if p.Table != "objects" && p.Table != "buckets" {
			continue
		}
		full := "storage." + pg.QuoteIdent(p.Table)
		var exists bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from pg_policies where schemaname = 'storage' and tablename = $1 and policyname = $2)`,
			p.Table, p.Name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		var roles []string
		for _, r := range p.Roles {
			if strings.EqualFold(r, "public") {
				roles = append(roles, "public")
			} else {
				roles = append(roles, pg.QuoteIdent(r))
			}
		}
		q := "create policy " + pg.QuoteIdent(p.Name) + " on " + full + " as " + strings.ToLower(p.Permissive) + " for " + strings.ToLower(p.Cmd)
		if len(roles) > 0 {
			q += " to " + strings.Join(roles, ", ")
		}
		if p.Qual != nil {
			q += " using (" + *p.Qual + ")"
		}
		if p.WithCheck != nil {
			q += " with check (" + *p.WithCheck + ")"
		}
		if _, err := tx.Exec(ctx, "alter table "+full+" enable row level security"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "savepoint gb_pol"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, q); err != nil {
			im.fail("storage policy %q: %v", p.Name, err)
			if _, rerr := tx.Exec(ctx, "rollback to savepoint gb_pol"); rerr != nil {
				return rerr
			}
			continue
		}
		im.rep.StoragePolicy++
		if _, err := tx.Exec(ctx, "release savepoint gb_pol"); err != nil {
			return err
		}
	}
	return nil
}

// schemaCheck restores the public schema (no data) into a scratch database
// cloned from kilerstack_template and reports the errors. The scratch database
// is dropped at the end. Extensions that an import would install are
// installed there too.
func (im *importer) schemaCheck(ctx context.Context, toInstall []ExtReport) {
	rep := im.rep
	docker, ctr := im.a.Cfg.DockerBin, im.a.Cfg.DBHost()
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	scratch := "gbdry_" + hex.EncodeToString(b)
	file := "/tmp/gb-dryrun-" + im.p.Ref + ".dump"
	bg := context.WithoutCancel(ctx)

	err := im.a.Cluster.Runner.WithLock(ctx, func(ctx context.Context) error {
		conn, err := im.a.Manager.AdminConn(ctx, "template1")
		if err != nil {
			return err
		}
		defer conn.Close(bg)
		if err := bootstrap.CreateFromTemplate(ctx, conn, scratch, bootstrap.TemplateDB); err != nil {
			return err
		}
		return ensureOwner(ctx, conn, scratch)
	})
	if err != nil {
		im.warn("schema check skipped: %v", err)
		return
	}
	defer func() {
		_, _, _ = containerExec(bg, docker, ctr, "rm", "-f", file)
		if conn, err := im.a.Manager.AdminConn(bg, "template1"); err == nil {
			_, _ = conn.Exec(bg, "drop database if exists "+pg.QuoteIdent(scratch)+" with (force)")
			conn.Close(bg)
		}
	}()
	sc, err := im.a.Manager.AdminConn(ctx, scratch)
	if err != nil {
		im.warn("schema check skipped: %v", err)
		return
	}
	for _, e := range toInstall {
		schema := e.Schema
		var ok bool
		_ = sc.QueryRow(ctx, `select exists(select 1 from pg_namespace where nspname = $1)`, schema).Scan(&ok)
		if !ok {
			schema = "extensions"
		}
		if _, err := sc.Exec(ctx, "create extension if not exists "+pg.QuoteIdent(e.Name)+" with schema "+pg.QuoteIdent(schema)); err != nil {
			rep.SchemaCheck = append(rep.SchemaCheck, fmt.Sprintf("extension %s: %v", e.Name, err))
		}
	}
	sc.Close(bg)

	im.step("checking that schema public restores (scratch database %s)", scratch)
	if err := im.src.dump(ctx, file, true, im.schemas...); err != nil {
		im.warn("schema check skipped: %v", err)
		return
	}
	_, stderr, err := containerExec(ctx, docker, ctr, "pg_restore", "-U", "supabase_admin", "-d", scratch, "--no-owner", "--role=postgres", file)
	rep.SchemaChecked = true
	errs, ignored := restoreErrors(stderr)
	if err != nil && len(errs) == 0 && len(ignored) == 0 {
		errs = []string{strings.TrimSpace(stderr + " " + err.Error())}
	}
	rep.SchemaCheck = append(rep.SchemaCheck, errs...)
}

// dropUserAuthTriggers removes the triggers that user code put on auth tables
// (they call functions in public). A clean restore drops those functions, and
// Postgres refuses while a trigger depends on them. The trigger step
// recreates them from the source afterwards.
func (im *importer) dropUserAuthTriggers(ctx context.Context, tgt *pgx.Conn) error {
	rows, err := tgt.Query(ctx, `select c.relname, t.tgname from pg_trigger t
		join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace
		join pg_proc p on p.oid = t.tgfoid join pg_namespace pn on pn.oid = p.pronamespace
		where n.nspname = 'auth' and not t.tgisinternal and pn.nspname <> 'auth'`)
	if err != nil {
		return err
	}
	type tr struct{ table, name string }
	var list []tr
	for rows.Next() {
		var x tr
		if err := rows.Scan(&x.table, &x.name); err != nil {
			rows.Close()
			return err
		}
		list = append(list, x)
	}
	rows.Close()
	for _, x := range list {
		im.step("dropping trigger %s on auth.%s (recreated after the restore)", x.name, x.table)
		if _, err := tgt.Exec(ctx, "drop trigger "+pg.QuoteIdent(x.name)+" on auth."+pg.QuoteIdent(x.table)); err != nil {
			return err
		}
	}
	return nil
}

// copyPublication adds the tables of the source's supabase_realtime
// publication to the project's publication. pg_dump of a schema does not
// carry publication membership.
func (im *importer) copyPublication(ctx context.Context, tgt *pgx.Conn) error {
	var tables []struct {
		Schema string `json:"schema"`
		Table  string `json:"table"`
	}
	if err := im.src.queryJSON(ctx, `select coalesce(json_agg(json_build_object('schema', schemaname, 'table', tablename) order by schemaname, tablename), '[]')
		from pg_publication_tables where pubname = 'supabase_realtime' and schemaname = any(`+schemaArray(im.schemas)+`)`, &tables); err != nil {
		return err
	}
	for _, t := range tables {
		full := pg.QuoteIdent(t.Schema) + "." + pg.QuoteIdent(t.Table)
		var in bool
		if err := tgt.QueryRow(ctx, `select exists(select 1 from pg_publication_tables where pubname = 'supabase_realtime' and schemaname = $1 and tablename = $2)`,
			t.Schema, t.Table).Scan(&in); err != nil {
			return err
		}
		if !in {
			if _, err := tgt.Exec(ctx, "alter publication supabase_realtime add table "+full); err != nil {
				im.fail("realtime publication %s: %v", full, err)
				continue
			}
		}
		im.rep.Realtime = append(im.rep.Realtime, t.Schema+"."+t.Table)
	}
	if len(im.rep.Realtime) > 0 {
		im.step("supabase_realtime publication: %s", strings.Join(im.rep.Realtime, ", "))
	}
	return nil
}

func schemaArray(schemas []string) string {
	l := make([]string, len(schemas))
	for i, x := range schemas {
		l[i] = pg.QuoteLiteral(x)
	}
	return "array[" + strings.Join(l, ",") + "]"
}
