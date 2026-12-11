package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/buildinfo"
	"github.com/kilerstack/kilerstack/internal/functions"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Result describes an install or update: what it did, or (dry run) would do.
type Result struct {
	ID             string   `json:"id"`
	Version        string   `json:"version"`
	Status         string   `json:"status,omitempty"`
	DryRun         bool     `json:"dry_run"`
	Permissions    []string `json:"permissions"`
	NewPermissions []string `json:"new_permissions,omitempty"`
	Functions      []string `json:"functions"`
	Cron           []string `json:"cron"`
	Triggers       []string `json:"triggers"`
	Exports        []string `json:"exports"`
	Uses           []string `json:"uses"`       // uses:<id>[(optional)]: the plugin calls the exports of these plugins
	Migrations     []string `json:"migrations"` // files that run (ran)
	MissingSecrets []string `json:"missing_secrets"`
	Notes          []string `json:"notes,omitempty"`
	// Dry run only: what the panel shows before the user confirms.
	Name     string    `json:"name,omitempty"`
	Summary  string    `json:"summary,omitempty"`
	Manifest *Manifest `json:"manifest,omitempty"`
	Readme   string    `json:"readme,omitempty"`
}

// maxReadme caps the README a dry run returns.
const maxReadme = 256 << 10

// describe adds the manifest and the README to a dry-run result.
func (r *Result) describe(pkg *Package) {
	r.Name, r.Summary, r.Manifest = pkg.Manifest.Name, pkg.Manifest.Summary, pkg.Manifest
	if b, err := os.ReadFile(filepath.Join(pkg.Dir, "README.md")); err == nil {
		if len(b) > maxReadme {
			b = b[:maxReadme]
		}
		r.Readme = strings.ToValidUTF8(string(b), "")
	}
}

func newResult(m *Manifest, pending []Migration) *Result {
	r := &Result{ID: m.ID, Version: m.Version, Permissions: []string{}, Functions: functionNames(m), Cron: []string{},
		Triggers: []string{}, Exports: []string{}, Uses: m.uses(), Migrations: []string{}, MissingSecrets: []string{}}
	r.Exports = append(r.Exports, m.Exports...)
	for _, p := range m.perms {
		r.Permissions = append(r.Permissions, p.String())
	}
	if m.hasPerm(PermCron) {
		for _, j := range m.Cron {
			c := CronName(m.ID, j.Name) + " (" + j.Schedule + ")"
			if j.Function != "" {
				c += " -> " + FunctionName(m.ID, j.Function)
			}
			r.Cron = append(r.Cron, c)
		}
	}
	for i, t := range m.Triggers {
		r.Triggers = append(r.Triggers, fmt.Sprintf("%s: after %s on %s -> %s", TriggerName(m.ID, i+1), strings.Join(t.Events, ", "), t.Table, t.Run))
	}
	for _, f := range pending {
		r.Migrations = append(r.Migrations, f.File)
	}
	for _, f := range m.Secrets {
		if f.Required {
			r.MissingSecrets = append(r.MissingSecrets, f.Key)
		}
	}
	return r
}

// precheck checks what an install or update needs from the server and the
// project: kilerstack version, required plugins, the functions runtime,
// function names, and the tables of permissions and triggers.
func (s *Service) precheck(ctx context.Context, p *project.Project, m *Manifest) error {
	if m.Kilerstack != "" {
		r, _ := ParseRange(m.Kilerstack)
		if v, err := ParseVersion(strings.TrimPrefix(buildinfo.Version(), "v")); err == nil && !r.Match(v) {
			return refuse(400, "the plugin needs kilerstack %s; this server is %s", m.Kilerstack, v)
		}
	}
	for _, req := range m.Requires {
		r, err := s.get(ctx, p.Ref, req.ID)
		if err != nil {
			return err
		}
		if (r == nil || r.Orphaned) && req.Optional {
			continue
		}
		if r == nil || r.Orphaned {
			return refuse(400, "the plugin requires plugin %s: install it first", req.ID)
		}
		if req.Version != "" {
			rng, _ := ParseRange(req.Version)
			if v, err := ParseVersion(r.Version); err != nil || !rng.Match(v) {
				return refuse(400, "the plugin requires %s %s; version %s is installed", req.ID, req.Version, r.Version)
			}
		}
	}
	// Env names are PLUGIN_<ID>_...: ids whose prefixes overlap (notes and
	// notes-demo) could read each other's names, so they cannot share a project.
	recs, err := s.records(ctx, p.Ref)
	if err != nil {
		return err
	}
	for _, r := range recs {
		a, b := SecretPrefix(r.ID), SecretPrefix(m.ID)
		if r.ID != m.ID && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a)) {
			return refuse(409, "plugin %s cannot be installed next to plugin %s: their env names (%s, %s) overlap", m.ID, r.ID, b, a)
		}
	}
	if len(m.Functions) > 0 && !functions.Builtin(s.m) {
		return refuse(400, "plugin functions need the builtin functions runtime (KILERSTACK_FUNCTIONS=builtin): "+
			"only it can hold a function to the net: list of the manifest. This server runs the container runtime.")
	}
	for _, name := range functionNames(m) {
		owner, exists, err := functions.OwnerOf(ctx, s.m, p.Ref, name)
		if err != nil {
			return err
		}
		if exists && owner != m.ID {
			if owner == "" {
				return refuse(409, "function %s already exists in the project (deployed without a plugin): delete or rename it first", name)
			}
			return refuse(409, "function %s belongs to plugin %s", name, owner)
		}
	}
	return s.withAdmin(ctx, p, func(tx pgx.Tx) error {
		if _, err := checkTables(ctx, tx, m.perms); err != nil {
			return refuse(400, "%v", err)
		}
		for i, t := range m.Triggers {
			schema, table, _ := strings.Cut(t.Table, ".")
			var ok bool
			if err := tx.QueryRow(ctx, `select exists(select from pg_class c join pg_namespace n on n.oid = c.relnamespace
				where n.nspname = $1 and c.relname = $2 and c.relkind in ('r', 'p'))`, schema, table).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return refuse(400, "triggers[%d]: table %s does not exist in this project (create it before you install the plugin)", i, t.Table)
			}
		}
		return nil
	})
}

// Install installs a package into a project. With dryRun it only checks.
// On any failure everything the install made is removed again: schema,
// login, grants, triggers, cron jobs, functions, secrets, records, package.
// A plugin whose data was kept by an earlier uninstall (orphaned) continues
// from its recorded migrations.
func (s *Service) Install(ctx context.Context, p *project.Project, pkg *Package, dryRun bool) (*Result, error) {
	defer s.lock(p.Ref)()
	m := pkg.Manifest
	rec, err := s.get(ctx, p.Ref, m.ID)
	if err != nil {
		return nil, err
	}
	if rec != nil && !rec.Orphaned {
		return nil, refuse(409, "plugin %s %s is already installed: use update", m.ID, rec.Version)
	}
	adopt := rec != nil // orphaned data from an earlier install
	var applied []AppliedMigration
	if adopt {
		if applied, err = s.migrations(ctx, p.Ref, m.ID); err != nil {
			return nil, err
		}
	} else if err := s.schemaFree(ctx, p, m.ID); err != nil {
		return nil, err
	}
	pending, err := pendingMigrations(pkg, applied)
	if err != nil {
		return nil, err
	}
	if err := s.precheck(ctx, p, m); err != nil {
		return nil, err
	}
	res := newResult(m, pending)
	if adopt {
		res.Notes = append(res.Notes, "the data of an earlier install is kept (orphaned); the install continues from its recorded migrations")
	}
	if dryRun {
		res.DryRun = true
		res.describe(pkg)
		return res, nil
	}

	ran, err := s.install(ctx, p, pkg, pending, adopt)
	if err != nil {
		bg := context.WithoutCancel(ctx)
		if rerr := s.rollbackInstall(bg, p, m, ran, adopt); rerr != nil {
			s.m.Log.Error("plugin: install rollback", "ref", p.Ref, "plugin", m.ID, "err", rerr)
			return nil, fmt.Errorf("install failed: %w (rolling back also failed: %v)", err, rerr)
		}
		var ue *userError
		if errors.As(err, &ue) {
			return nil, &userError{status: ue.status, msg: "install failed, nothing was kept: " + ue.msg}
		}
		return nil, fmt.Errorf("install failed, nothing was kept: %w", err)
	}
	if res.Status, err = s.refreshStatus(ctx, p.Ref, m.ID); err != nil {
		return nil, err
	}
	if res.MissingSecrets, err = s.missingSecrets(ctx, p.Ref, m); err != nil {
		return nil, err
	}
	s.m.Log.Info("plugin installed", "ref", p.Ref, "plugin", m.ID, "version", m.Version, "status", res.Status)
	return res, nil
}

// schemaFree refuses an install when the plugin schema already exists
// without an install record (made by hand, or left by a failed cleanup).
func (s *Service) schemaFree(ctx context.Context, p *project.Project, id string) error {
	return s.withAdmin(ctx, p, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `select exists(select from pg_namespace where nspname = $1)`, SchemaName(id)).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return refuse(409, "schema %s already exists but no plugin %s is recorded: drop the schema first", SchemaName(id), id)
		}
		return nil
	})
}

// install does the work; it returns the migration files that committed.
func (s *Service) install(ctx context.Context, p *project.Project, pkg *Package, pending []Migration, adopt bool) ([]Migration, error) {
	m := pkg.Manifest
	login := LoginName(p.DBName, m.ID)
	if err := ensureLogin(ctx, s.m, p, m.ID, true); err != nil {
		return nil, err
	}
	if err := s.withAdmin(ctx, p, func(tx pgx.Tx) error { return ensureSchema(ctx, tx.Conn(), p, m.ID) }); err != nil {
		return nil, err
	}
	stored := map[string]any{}
	if adopt {
		var err error
		if stored, err = s.storedSettings(ctx, p.Ref, m.ID); err != nil {
			return nil, err
		}
	}
	var ran []Migration
	err := s.withLogin(ctx, p, m.ID, migrationTimeout, func(conn *pgx.Conn) error {
		// The settings table first, so migrations can call setting().
		if err := syncSettings(ctx, conn, m.ID, EffectiveSettings(m, stored)); err != nil {
			return err
		}
		var err error
		ran, err = runFiles(ctx, conn, pending, false)
		return err
	})
	if err != nil {
		return ran, refuse(400, "%v", err)
	}
	if err := s.applyDB(ctx, p, login, m, true); err != nil {
		return ran, err
	}
	if err := s.deployFunctions(ctx, p, pkg, false); err != nil {
		return ran, err
	}
	if err := s.storePackage(p.Ref, m.ID, pkg.Dir); err != nil {
		return ran, err
	}
	return ran, s.writeRecord(ctx, p.Ref, m, ran, false)
}

// applyDB makes grants, triggers, exports and cron jobs match a manifest in
// one superuser transaction. on false: no triggers, exports or cron jobs
// (disabled).
func (s *Service) applyDB(ctx context.Context, p *project.Project, login string, m *Manifest, on bool) error {
	err := s.withAdmin(ctx, p, func(tx pgx.Tx) error {
		if err := applyGrants(ctx, tx, login, SchemaName(m.ID), m.perms); err != nil {
			return err
		}
		if err := dropTriggers(ctx, tx, m.ID); err != nil {
			return err
		}
		if err := lockFunctions(ctx, tx, login, m.ID); err != nil {
			return err
		}
		if on {
			if err := createTriggers(ctx, tx, login, m); err != nil {
				return err
			}
			if err := grantExports(ctx, tx, m); err != nil {
				return err
			}
		}
		if err := s.syncUses(ctx, tx, p, m, on); err != nil {
			return err
		}
		return setCron(ctx, tx, login, m, on)
	})
	var ue *userError
	if err != nil && !errors.As(err, &ue) {
		err = refuse(400, "%v", err)
	}
	return err
}

// deployFunctions deploys the functions of a package as isolated functions
// owned by the plugin, with the net: hosts as their network list.
func (s *Service) deployFunctions(ctx context.Context, p *project.Project, pkg *Package, disabled bool) error {
	m := pkg.Manifest
	var fns []functions.OwnedFunction
	for _, f := range m.Functions {
		fns = append(fns, functions.OwnedFunction{Slug: FunctionName(m.ID, f.Slug), Dir: pkg.FuncDirs[f.Slug],
			VerifyJWT: f.JWT(), NetAllow: m.NetHosts()})
	}
	if err := functions.DeployOwned(ctx, s.m, p.Ref, m.ID, fns); err != nil {
		return err
	}
	if err := functions.SetOwnedDisabled(ctx, s.m, p.Ref, m.ID, disabled); err != nil {
		return err
	}
	// Secrets of the plugin name exactly its functions.
	_, err := s.m.Meta.Exec(ctx, `update project_env set functions = $3 where ref = $1 and scope = 'functions' and starts_with(key, $2)`,
		p.Ref, SecretPrefix(m.ID), functionNames(m))
	return err
}

// storePackage copies a package to <data dir>/plugins/<ref>/<id>/.
func (s *Service) storePackage(ref, id, src string) error {
	dst := s.packageDir(ref, id)
	if filepath.Clean(src) == filepath.Clean(dst) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp := dst + ".new"
	_ = os.RemoveAll(tmp)
	if err := copyTree(src, tmp); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// rollbackInstall removes what a failed install made. For an orphaned plugin
// (adopt) the data stays and the login goes back to a NOLOGIN owner.
func (s *Service) rollbackInstall(ctx context.Context, p *project.Project, m *Manifest, ran []Migration, adopt bool) error {
	var errs []error
	errs = append(errs, functions.RemoveOwned(ctx, s.m, p.Ref, m.ID))
	errs = append(errs, s.withAdmin(ctx, p, func(tx pgx.Tx) error {
		if err := setCron(ctx, tx, "", m, false); err != nil {
			return err
		}
		if err := dropTriggers(ctx, tx, m.ID); err != nil {
			return err
		}
		if adopt {
			return revokeAll(ctx, tx, LoginName(p.DBName, m.ID), SchemaName(m.ID))
		}
		_, err := tx.Exec(ctx, "drop schema if exists "+quoteSchema(m.ID)+" cascade")
		return err
	}))
	_, err := s.m.Meta.Exec(ctx, `delete from project_env where ref = $1 and scope = 'functions' and starts_with(key, $2)`,
		p.Ref, SecretPrefix(m.ID))
	errs = append(errs, err)
	s.logins.Delete(p.Ref + "/" + m.ID)
	if adopt {
		errs = append(errs, ensureLogin(ctx, s.m, p, m.ID, false))
		// The files that ran changed the kept data: record them so they do not run twice.
		errs = append(errs, pgx.BeginFunc(ctx, s.m.Meta, func(tx pgx.Tx) error { return recordMigrations(ctx, tx, p.Ref, m.ID, ran) }))
		return errors.Join(errs...)
	}
	errs = append(errs, dropLogin(ctx, s.m, p, m.ID))
	_, err = s.m.Meta.Exec(ctx, `delete from plugins where ref = $1 and id = $2`, p.Ref, m.ID)
	errs = append(errs, err, os.RemoveAll(s.packageDir(p.Ref, m.ID)))
	return errors.Join(errs...)
}
