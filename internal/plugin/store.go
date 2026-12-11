package plugin

// Install records in the meta DB (sql/0710_plugins_meta.sql).

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/project"
)

// Plugin statuses.
const (
	StatusInstalled  = "installed"
	StatusNeedsSetup = "needs-setup"
	StatusDisabled   = "disabled"
	StatusError      = "error"
	StatusOrphaned   = "orphaned"
)

// Record is one installed plugin of a project.
type Record struct {
	Ref         string     `json:"-"`
	ID          string     `json:"id"`
	Version     string     `json:"version"`
	Status      string     `json:"status"`
	Disabled    bool       `json:"disabled"`
	Orphaned    bool       `json:"data_orphaned"`
	Error       string     `json:"error,omitempty"`
	Manifest    *Manifest  `json:"-"`
	HealthOK    *bool      `json:"health_ok"`
	HealthError string     `json:"health_error,omitempty"`
	HealthAt    *time.Time `json:"health_at,omitempty"`
	InstalledAt time.Time  `json:"installed_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// AppliedMigration is one recorded migration file.
type AppliedMigration struct {
	File      string    `json:"file"`
	Checksum  string    `json:"checksum"`
	AppliedAt time.Time `json:"applied_at"`
}

const recCols = `id, version, status, disabled, data_orphaned, error, manifest, health_ok, health_error, health_at, installed_at, updated_at`

func scanRecord(ref string, row pgx.Row) (*Record, error) {
	r := &Record{Ref: ref}
	var raw []byte
	if err := row.Scan(&r.ID, &r.Version, &r.Status, &r.Disabled, &r.Orphaned, &r.Error, &raw, &r.HealthOK, &r.HealthError,
		&r.HealthAt, &r.InstalledAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	m := &Manifest{}
	if err := json.Unmarshal(raw, m); err != nil {
		return nil, err
	}
	m.Validate() // fills the parsed permissions; a stored manifest was valid
	r.Manifest = m
	return r, nil
}

// get returns the record of a plugin, or nil.
func (s *Service) get(ctx context.Context, ref, id string) (*Record, error) {
	r, err := scanRecord(ref, s.m.Meta.QueryRow(ctx, `select `+recCols+` from plugins where ref=$1 and id=$2`, ref, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// records lists the plugins of a project.
func (s *Service) records(ctx context.Context, ref string) ([]*Record, error) {
	rows, err := s.m.Meta.Query(ctx, `select `+recCols+` from plugins where ref=$1 order by id`, ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Record
	for rows.Next() {
		r, err := scanRecord(ref, rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) migrations(ctx context.Context, ref, id string) ([]AppliedMigration, error) {
	rows, err := s.m.Meta.Query(ctx, `select file, checksum, applied_at from plugin_migrations where ref=$1 and id=$2 order by file`, ref, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[AppliedMigration])
}

// storedSettings returns the values the user set (no defaults).
func (s *Service) storedSettings(ctx context.Context, ref, id string) (map[string]any, error) {
	rows, err := s.m.Meta.Query(ctx, `select key, value from plugin_settings where ref=$1 and id=$2`, ref, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]any{}
	for rows.Next() {
		var k string
		var raw []byte
		if err := rows.Scan(&k, &raw); err != nil {
			return nil, err
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// secretsSet reports which secrets of the manifest have a value.
func (s *Service) secretsSet(ctx context.Context, ref string, m *Manifest) (map[string]bool, error) {
	env, err := s.m.ProjectEnv(ctx, ref, project.ScopeFunctions)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, f := range m.Secrets {
		_, out[f.Key] = env[SecretEnv(m.ID, f.Key)]
	}
	return out, nil
}

// missingSecrets lists the required secrets that have no value.
func (s *Service) missingSecrets(ctx context.Context, ref string, m *Manifest) ([]string, error) {
	set, err := s.secretsSet(ctx, ref, m)
	if err != nil {
		return nil, err
	}
	missing := []string{}
	for _, f := range m.Secrets {
		if f.Required && !set[f.Key] {
			missing = append(missing, f.Key)
		}
	}
	return missing, nil
}

// statusOf derives the status of a record.
func statusOf(r *Record, missing []string) string {
	switch {
	case r.Orphaned:
		return StatusOrphaned
	case r.Disabled:
		return StatusDisabled
	case r.Error != "":
		return StatusError
	case len(missing) > 0:
		return StatusNeedsSetup
	}
	return StatusInstalled
}

// refreshStatus stores the derived status of a plugin and returns it.
func (s *Service) refreshStatus(ctx context.Context, ref, id string) (string, error) {
	r, err := s.get(ctx, ref, id)
	if err != nil || r == nil {
		return "", err
	}
	missing, err := s.missingSecrets(ctx, ref, r.Manifest)
	if err != nil {
		return "", err
	}
	st := statusOf(r, missing)
	if st != r.Status {
		_, err = s.m.Meta.Exec(ctx, `update plugins set status=$3 where ref=$1 and id=$2`, ref, id, st)
	}
	return st, err
}

// writeRecord inserts or replaces the record of a plugin and adds the
// migration files that ran.
func (s *Service) writeRecord(ctx context.Context, ref string, m *Manifest, ran []Migration, disabled bool) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tx, err := s.m.Meta.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `insert into plugins (ref, id, version, status, disabled, data_orphaned, error, manifest)
		values ($1, $2, $3, $4, $5, false, '', $6)
		on conflict (ref, id) do update set version = excluded.version, status = excluded.status, disabled = excluded.disabled,
		  data_orphaned = false, error = '', manifest = excluded.manifest, updated_at = now()`,
		ref, m.ID, m.Version, StatusInstalled, disabled, raw); err != nil {
		return err
	}
	if err := recordMigrations(ctx, tx, ref, m.ID, ran); err != nil {
		return err
	}
	// Settings the manifest no longer has go away.
	keys := make([]string, 0, len(m.Settings))
	for _, f := range m.Settings {
		keys = append(keys, f.Key)
	}
	if _, err := tx.Exec(ctx, `delete from plugin_settings where ref=$1 and id=$2 and not (key = any($3))`, ref, m.ID, keys); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func recordMigrations(ctx context.Context, tx pgx.Tx, ref, id string, ran []Migration) error {
	for _, f := range ran {
		if _, err := tx.Exec(ctx, `insert into plugin_migrations (ref, id, file, checksum) values ($1, $2, $3, $4)
			on conflict (ref, id, file) do nothing`, ref, id, f.File, f.Checksum); err != nil {
			return err
		}
	}
	return nil
}

// pendingMigrations returns the files of a package that have not run, and
// an error when a recorded file changed.
func pendingMigrations(pkg *Package, applied []AppliedMigration) ([]Migration, error) {
	done := map[string]string{}
	for _, a := range applied {
		done[a.File] = a.Checksum
	}
	var out []Migration
	for _, f := range pkg.Migrations {
		sum, ok := done[f.File]
		switch {
		case !ok:
			out = append(out, f)
		case sum != f.Checksum:
			return nil, &userError{status: 400, msg: "sql/" + f.File + " changed after it was applied (checksum differs): " +
				"a recorded migration never runs again; put the change in a new file"}
		}
	}
	return out, nil
}

// functionNames are the Edge Function names of a manifest, sorted.
func functionNames(m *Manifest) []string {
	out := make([]string, 0, len(m.Functions))
	for _, f := range m.Functions {
		out = append(out, FunctionName(m.ID, f.Slug))
	}
	slices.Sort(out)
	return out
}
