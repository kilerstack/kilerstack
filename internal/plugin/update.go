package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/project"
)

// Update replaces the installed version of a plugin with a package.
//
//   - Only migration files with a new name run, all in one transaction. A
//     recorded file whose checksum changed is refused.
//   - A manifest that asks for more permissions (or triggers) than the
//     installed one needs approve.
//   - Functions are redeployed; grants, triggers and cron jobs follow the new
//     manifest.
//
// A failed migration changes nothing. A failure after the migrations puts the
// previous package, grants, triggers, cron jobs and functions back; the new
// migrations stay applied and recorded (the database cannot go back).
func (s *Service) Update(ctx context.Context, p *project.Project, id string, pkg *Package, approve, dryRun bool) (*Result, error) {
	defer s.lock(p.Ref)()
	m := pkg.Manifest
	if m.ID != id {
		return nil, refuse(400, "the package is plugin %s, not %s", m.ID, id)
	}
	rec, err := s.installed(ctx, p.Ref, id)
	if err != nil {
		return nil, err
	}
	oldV, _ := ParseVersion(rec.Version)
	newV, _ := ParseVersion(m.Version)
	if newV.Compare(oldV) < 0 {
		return nil, refuse(400, "version %s is older than the installed %s: migrations cannot go back", m.Version, rec.Version)
	}
	applied, err := s.migrations(ctx, p.Ref, id)
	if err != nil {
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
	res.NewPermissions = PermissionIncrease(rec.Manifest, m)
	if len(res.NewPermissions) > 0 && !approve && !dryRun {
		return nil, &userError{status: 409, msg: "the new version asks for more permissions; approve them to update " +
			"(approve_permissions=true, CLI --approve)", extra: map[string]any{"needs_approval": true, "new_permissions": res.NewPermissions}}
	}
	if dryRun {
		res.DryRun = true
		res.describe(pkg)
		res.MissingSecrets, err = s.missingSecrets(ctx, p.Ref, m)
		return res, err
	}
	old, err := s.loadInstalledPackage(p.Ref, id)
	if err != nil {
		return nil, err
	}
	// Keep the old package aside until the update is done.
	prev := s.packageDir(p.Ref, id) + ".prev"
	_ = os.RemoveAll(prev)
	if err := copyTree(old.Dir, prev); err != nil {
		return nil, err
	}
	defer os.RemoveAll(prev)
	oldPkg, ps := Load(prev)
	if ps != nil {
		return nil, fmt.Errorf("previous package: %v", ps)
	}

	if err := ensureLogin(ctx, s.m, p, id, true); err != nil {
		return nil, err
	}
	stored, err := s.storedSettings(ctx, p.Ref, id)
	if err != nil {
		return nil, err
	}
	err = s.withLogin(ctx, p, id, migrationTimeout, func(conn *pgx.Conn) error {
		_, err := runFiles(ctx, conn, pending, true)
		return err
	})
	if err != nil {
		return nil, refuse(400, "update failed, version %s stays: %v", rec.Version, err)
	}
	if err := pgx.BeginFunc(ctx, s.m.Meta, func(tx pgx.Tx) error { return recordMigrations(ctx, tx, p.Ref, id, pending) }); err != nil {
		return nil, err
	}
	if err := s.applyVersion(ctx, p, pkg, stored, rec.Disabled); err != nil {
		bg := context.WithoutCancel(ctx)
		if rerr := s.applyVersion(bg, p, oldPkg, stored, rec.Disabled); rerr != nil {
			s.m.Log.Error("plugin: update rollback", "ref", p.Ref, "plugin", id, "err", rerr)
		}
		msg := fmt.Sprintf("update failed, version %s is active again", rec.Version)
		if len(pending) > 0 {
			msg += " (the new migrations stay applied and recorded)"
		}
		var ue *userError
		if errors.As(err, &ue) {
			return nil, &userError{status: ue.status, msg: msg + ": " + ue.msg}
		}
		return nil, fmt.Errorf("%s: %w", msg, err)
	}
	if err := s.writeRecord(ctx, p.Ref, m, nil, rec.Disabled); err != nil {
		return nil, err
	}
	// Secrets the new manifest no longer has go away.
	keep := map[string]bool{}
	for _, f := range m.Secrets {
		keep[SecretEnv(id, f.Key)] = true
	}
	if err := s.dropSecretsExcept(ctx, p.Ref, id, keep); err != nil {
		return nil, err
	}
	if res.Status, err = s.refreshStatus(ctx, p.Ref, id); err != nil {
		return nil, err
	}
	if res.MissingSecrets, err = s.missingSecrets(ctx, p.Ref, m); err != nil {
		return nil, err
	}
	s.m.Log.Info("plugin updated", "ref", p.Ref, "plugin", id, "from", rec.Version, "to", m.Version)
	return res, nil
}

// applyVersion makes the database rights, triggers, cron jobs, functions,
// settings table and stored package match a package.
func (s *Service) applyVersion(ctx context.Context, p *project.Project, pkg *Package, stored map[string]any, disabled bool) error {
	m := pkg.Manifest
	if err := s.withLogin(ctx, p, m.ID, migrationTimeout, func(conn *pgx.Conn) error {
		return syncSettings(ctx, conn, m.ID, EffectiveSettings(m, stored))
	}); err != nil {
		return err
	}
	if err := s.applyDB(ctx, p, LoginName(p.DBName, m.ID), m, !disabled); err != nil {
		return err
	}
	if err := s.deployFunctions(ctx, p, pkg, disabled); err != nil {
		return err
	}
	return s.storePackage(p.Ref, m.ID, pkg.Dir)
}

// dropSecretsExcept removes the plugin secrets that keep does not name.
func (s *Service) dropSecretsExcept(ctx context.Context, ref, id string, keep map[string]bool) error {
	rows, err := s.m.Meta.Query(ctx, `select key from project_env where ref = $1 and scope = 'functions' and starts_with(key, $2)`,
		ref, SecretPrefix(id))
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, k := range keys {
		if !keep[k] {
			if _, err := s.m.Meta.Exec(ctx, `delete from project_env where ref = $1 and scope = 'functions' and key = $2`, ref, k); err != nil {
				return err
			}
		}
	}
	return nil
}
