package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kilerstack/kilerstack/internal/backup"
	"github.com/kilerstack/kilerstack/internal/functions"
	"github.com/kilerstack/kilerstack/internal/project"
)

// SetEnabled disables a plugin (cron jobs and triggers removed, functions
// answer 503, data stays) or enables it again.
func (s *Service) SetEnabled(ctx context.Context, p *project.Project, id string, on bool) (string, error) {
	defer s.lock(p.Ref)()
	rec, err := s.installed(ctx, p.Ref, id)
	if err != nil {
		return "", err
	}
	if on {
		if err := ensureLogin(ctx, s.m, p, id, true); err != nil {
			return "", err
		}
	}
	if err := s.applyDB(ctx, p, LoginName(p.DBName, id), rec.Manifest, on); err != nil {
		return "", err
	}
	if err := functions.SetOwnedDisabled(ctx, s.m, p.Ref, id, !on); err != nil {
		return "", err
	}
	if _, err := s.m.Meta.Exec(ctx, `update plugins set disabled = $3, error = '', updated_at = now() where ref = $1 and id = $2`,
		p.Ref, id, !on); err != nil {
		return "", err
	}
	return s.refreshStatus(ctx, p.Ref, id)
}

// UninstallResult tells what an uninstall did.
type UninstallResult struct {
	ID       string `json:"id"`
	KeptData bool   `json:"kept_data"`
	BackupID int64  `json:"backup_id"`
}

// Uninstall removes a plugin. A backup of the project is taken first.
// keepData leaves the schema with its data, marks the plugin orphaned and
// turns the login into a NOLOGIN owner of the kept objects; everything else
// goes. Without keepData, sql/uninstall.sql runs as the plugin login, then the
// schema and the login are dropped. An object outside the plugin that depends
// on plugin data (a foreign key, a view) stops it before anything changes.
func (s *Service) Uninstall(ctx context.Context, p *project.Project, id string, keepData bool) (*UninstallResult, error) {
	defer s.lock(p.Ref)()
	rec, err := s.get(ctx, p.Ref, id)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, refuse(404, "plugin %s is not installed in project %s", id, p.Ref)
	}
	if rec.Orphaned && keepData {
		return nil, refuse(400, "the data of plugin %s is already kept without the plugin; uninstall without keep_data to remove it", id)
	}
	login := LoginName(p.DBName, id)
	if !rec.Orphaned {
		if err := s.checkRequiredBy(ctx, p.Ref, id); err != nil {
			return nil, err
		}
	}
	if !keepData {
		if err := s.checkDependents(ctx, p, id, login); err != nil {
			return nil, err
		}
	}
	a := s.app.Load()
	if a == nil {
		return nil, errors.New("uninstall needs the server (it takes a backup first)")
	}
	b, err := backup.For(a).Run(ctx, p.Ref, backup.KindPreUninstall)
	if err != nil {
		return nil, fmt.Errorf("backup before the uninstall failed, nothing was changed: %w", err)
	}
	if !keepData {
		if pkg, err := s.loadInstalledPackage(p.Ref, id); err == nil && strings.TrimSpace(pkg.Uninstall) != "" {
			if err := ensureLogin(ctx, s.m, p, id, true); err != nil {
				return nil, err
			}
			if err := s.withLogin(ctx, p, id, migrationTimeout, func(conn *pgx.Conn) error {
				return runUninstall(ctx, conn, pkg.Uninstall)
			}); err != nil {
				return nil, refuse(400, "sql/uninstall.sql failed, nothing was removed: %v", err)
			}
		}
	}
	if err := functions.RemoveOwned(ctx, s.m, p.Ref, id); err != nil {
		return nil, err
	}
	if err := s.withAdmin(ctx, p, func(tx pgx.Tx) error {
		if err := setCron(ctx, tx, login, rec.Manifest, false); err != nil {
			return err
		}
		if err := dropTriggers(ctx, tx, id); err != nil {
			return err
		}
		if err := revokeAll(ctx, tx, login, SchemaName(id)); err != nil {
			return err
		}
		if err := s.syncUses(ctx, tx, p, &Manifest{ID: id}, false); err != nil {
			return err
		}
		if keepData {
			return nil
		}
		// What the login owns goes first (RESTRICT: an outside dependent stops it), then the schema.
		if _, err := tx.Exec(ctx, "drop owned by "+quoteIdent(login)); err != nil {
			return dependentsError(id, err)
		}
		_, err := tx.Exec(ctx, "drop schema if exists "+quoteSchema(id)+" cascade")
		return err
	}); err != nil {
		return nil, err
	}
	if err := s.dropSecretsExcept(ctx, p.Ref, id, nil); err != nil {
		return nil, err
	}
	s.logins.Delete(p.Ref + "/" + id)
	res := &UninstallResult{ID: id, KeptData: keepData, BackupID: b.ID}
	if keepData {
		if err := ensureLogin(ctx, s.m, p, id, false); err != nil {
			return nil, err
		}
		if _, err := s.m.Meta.Exec(ctx, `update plugins set data_orphaned = true, status = $3, disabled = false, error = '',
			health_ok = null, health_error = '', health_at = null, updated_at = now() where ref = $1 and id = $2`,
			p.Ref, id, StatusOrphaned); err != nil {
			return nil, err
		}
		s.m.Log.Info("plugin uninstalled, data kept", "ref", p.Ref, "plugin", id, "backup", b.ID)
		return res, nil
	}
	if err := dropLogin(ctx, s.m, p, id); err != nil {
		return nil, err
	}
	if _, err := s.m.Meta.Exec(ctx, `delete from plugins where ref = $1 and id = $2`, p.Ref, id); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(s.packageDir(p.Ref, id)); err != nil {
		return nil, err
	}
	s.m.Log.Info("plugin uninstalled", "ref", p.Ref, "plugin", id, "backup", b.ID)
	return res, nil
}

// checkDependents tries DROP OWNED (RESTRICT) of the plugin login in a
// transaction that always rolls back. Postgres refuses it when an object
// outside the plugin depends on plugin data, and names the object.
func (s *Service) checkDependents(ctx context.Context, p *project.Project, id, login string) error {
	conn, err := s.m.AdminConn(ctx, p.DBName)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var exists bool
	if err := conn.QueryRow(ctx, `select exists(select from pg_roles where rolname = $1)`, login).Scan(&exists); err != nil || !exists {
		return err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	// Triggers are dropped by the uninstall anyway; they must not count.
	if err := dropTriggers(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "drop owned by "+quoteIdent(login)); err != nil {
		return dependentsError(id, err)
	}
	return nil
}

func dependentsError(id string, err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "2BP01" { // dependent_objects_still_exist
		detail := strings.ReplaceAll(strings.TrimSpace(pe.Detail), "\n", "; ")
		return &userError{status: 409, msg: fmt.Sprintf("cannot remove the data of plugin %s: %s. Remove that reference first, "+
			"or uninstall with keep_data. Nothing was changed.", id, detail), extra: map[string]any{"dependents": detail}}
	}
	return err
}

// Health runs the health check of a plugin and stores the result.
func (s *Service) Health(ctx context.Context, p *project.Project, id string) (bool, string, error) {
	rec, err := s.installed(ctx, p.Ref, id)
	if err != nil {
		return false, "", err
	}
	if rec.Manifest.Health == "" {
		return false, "", refuse(400, "plugin %s has no health check", id)
	}
	pkg, err := s.loadInstalledPackage(p.Ref, id)
	if err != nil {
		return false, "", err
	}
	if err := s.ensureLoginFresh(ctx, p, id); err != nil {
		return false, "", err
	}
	cctx, cancel := context.WithTimeout(ctx, healthTimeout+5*time.Second)
	defer cancel()
	herr := s.withLogin(cctx, p, id, healthTimeout, func(conn *pgx.Conn) error { return runHealth(cctx, conn, pkg.HealthSQL) })
	ok, msg := herr == nil, ""
	if herr != nil {
		msg = herr.Error()
	}
	_, err = s.m.Meta.Exec(ctx, `update plugins set health_ok = $3, health_error = $4, health_at = now() where ref = $1 and id = $2`,
		p.Ref, id, ok, msg)
	return ok, msg, err
}

// SetSettings changes setting values: a value is checked against the
// manifest; null resets a key to its default. The settings table and the
// function env follow.
func (s *Service) SetSettings(ctx context.Context, p *project.Project, id string, changes map[string]any) (map[string]any, error) {
	defer s.lock(p.Ref)()
	rec, err := s.installed(ctx, p.Ref, id)
	if err != nil {
		return nil, err
	}
	stored, err := s.storedSettings(ctx, p.Ref, id)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(changes))
	for k := range changes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	// Every bad value is reported, by key, so a form can show each one.
	var msgs []string
	fieldErrs := map[string]string{}
	for _, k := range keys {
		f, ok := field(rec.Manifest.Settings, k)
		if !ok {
			fieldErrs[k] = "not a setting of this plugin"
			msgs = append(msgs, fmt.Sprintf("%s is not a setting of plugin %s", k, id))
			continue
		}
		if changes[k] == nil {
			delete(stored, k)
			continue
		}
		v, err := ValidateValue(f, changes[k])
		if err != nil {
			fieldErrs[k] = strings.TrimPrefix(err.Error(), k+": ")
			msgs = append(msgs, err.Error())
			continue
		}
		stored[k] = v
	}
	if len(msgs) > 0 {
		return nil, &userError{status: 400, msg: strings.Join(msgs, "; "), extra: map[string]any{"errors": fieldErrs}}
	}
	eff := EffectiveSettings(rec.Manifest, stored)
	if err := s.ensureLoginFresh(ctx, p, id); err != nil {
		return nil, err
	}
	if err := s.withLogin(ctx, p, id, migrationTimeout, func(conn *pgx.Conn) error { return syncSettings(ctx, conn, id, eff) }); err != nil {
		return nil, err
	}
	if err := pgx.BeginFunc(ctx, s.m.Meta, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from plugin_settings where ref = $1 and id = $2`, p.Ref, id); err != nil {
			return err
		}
		for k, v := range stored {
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into plugin_settings (ref, id, key, value) values ($1, $2, $3, $4)`, p.Ref, id, k, raw); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	functions.DropCache(s.m, p.Ref)
	return eff, nil
}

// SetSecrets sets or deletes secrets of a plugin. Values are checked against
// their type and never returned. A secret reaches only the plugin's functions.
func (s *Service) SetSecrets(ctx context.Context, p *project.Project, id string, set map[string]string, del []string) (string, error) {
	defer s.lock(p.Ref)()
	rec, err := s.installed(ctx, p.Ref, id)
	if err != nil {
		return "", err
	}
	kv := map[string]string{}
	for k, v := range set {
		f, ok := field(rec.Manifest.Secrets, k)
		if !ok {
			return "", refuse(400, "%s is not a secret of plugin %s", k, id)
		}
		if v == "" {
			return "", refuse(400, "%s: empty value; use delete", k)
		}
		if _, err := ValidateValue(f, v); err != nil {
			return "", refuse(400, "%v", err)
		}
		kv[SecretEnv(id, k)] = v
	}
	for _, k := range del {
		if _, ok := field(rec.Manifest.Secrets, k); !ok {
			return "", refuse(400, "%s is not a secret of plugin %s", k, id)
		}
		kv[SecretEnv(id, k)] = ""
	}
	if len(kv) == 0 {
		return "", refuse(400, "nothing to change: send set or delete")
	}
	cur, err := s.m.ProjectEnv(ctx, p.Ref, project.ScopeFunctions)
	if err != nil {
		return "", err
	}
	for k, v := range kv {
		if v == "" {
			delete(cur, k)
		} else {
			cur[k] = v
		}
	}
	size := 0
	for k, v := range cur {
		size += len(k) + len(v)
	}
	if size > functions.MaxSecretsBytes {
		return "", refuse(400, "the function secrets of the project would be larger than %d KB", functions.MaxSecretsBytes>>10)
	}
	targets := &project.EnvTargets{Functions: functionNames(rec.Manifest)}
	if err := s.m.SetEnvsFor(context.WithoutCancel(ctx), p.Ref, project.ScopeFunctions, kv, targets); err != nil {
		return "", refuse(400, "%v", err)
	}
	functions.DropCache(s.m, p.Ref)
	return s.refreshStatus(ctx, p.Ref, id)
}
