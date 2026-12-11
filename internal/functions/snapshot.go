package functions

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"

	"github.com/kilerstack/kilerstack/internal/functions/runner"
	"github.com/kilerstack/kilerstack/internal/project"
)

// A project backup keeps the function files (a tar.gz of functions/<ref>/)
// and this snapshot of the meta rows, which the database dump does not hold.
// Secret values are never part of it: a restore lists the secret names that
// must be set again.

// SnapshotFile is the name of the snapshot inside the backup archive.
const SnapshotFile = ".kilerstack-functions.json"

// Snapshot is the meta part of a project's functions.
type Snapshot struct {
	Functions []SnapshotFunction `json:"functions"`
	// Secrets maps each function secret name to the functions it names
	// (null: every function that is not isolated). Names only, no values.
	Secrets map[string][]string `json:"secrets"`
}

// SnapshotFunction is one function row with its settings.
type SnapshotFunction struct {
	Slug      string   `json:"slug"`
	VerifyJWT bool     `json:"verify_jwt"`
	Isolated  bool     `json:"isolated"`
	NetAllow  []string `json:"net_allow"`
	// Owner is the plugin of the function (its install record is in the plugin part of the archive).
	Owner    string `json:"owner,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
}

// TakeSnapshot reads the function rows, settings and secret names of a project.
func TakeSnapshot(ctx context.Context, m *project.Manager, ref string) (*Snapshot, error) {
	s := shared(m)
	fns, err := s.list(ctx, ref)
	if err != nil {
		return nil, err
	}
	secrets, err := s.loadSecrets(ctx, ref)
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{Functions: []SnapshotFunction{}, Secrets: map[string][]string{}}
	for _, f := range fns {
		snap.Functions = append(snap.Functions, SnapshotFunction{Slug: f.Slug, VerifyJWT: f.VerifyJWT, Isolated: f.Isolated,
			NetAllow: f.NetAllow, Owner: f.Owner, Disabled: f.Disabled})
	}
	for _, sc := range secrets {
		snap.Secrets[sc.name] = sc.functions
	}
	return snap, nil
}

// RestoreSnapshot writes the function rows and settings of a snapshot under
// ref. Only functions whose files exist are recorded. It returns the secret
// names the functions expect, so the caller can say what to set again.
func RestoreSnapshot(ctx context.Context, m *project.Manager, ref string, snap *Snapshot) ([]string, error) {
	if snap == nil {
		return nil, nil
	}
	s := shared(m)
	tx, err := m.Meta.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	for _, f := range snap.Functions {
		if !ValidSlug(f.Slug) {
			return nil, fmt.Errorf("bad function name %q in the backup", f.Slug)
		}
		if !hasEntrypoint(filepath.Join(s.projectDir(ref), f.Slug)) {
			m.Log.Warn("restore: function files are missing; skipped", "ref", ref, "slug", f.Slug)
			continue
		}
		var net []string
		if f.NetAllow != nil {
			if net, err = parseNetList(f.NetAllow); err != nil {
				return nil, fmt.Errorf("function %s: %w", f.Slug, err)
			}
		}
		if _, err := tx.Exec(ctx, `insert into functions(ref, slug, verify_jwt) values($1,$2,$3)
			on conflict (ref, slug) do update set verify_jwt = excluded.verify_jwt,
			  version = functions.version + 1, deployed_at = now()`, ref, f.Slug, f.VerifyJWT); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `insert into function_settings(ref, slug, isolated, net_allow, owner, disabled)
			values($1,$2,$3,$4,nullif($5,''),$6)
			on conflict (ref, slug) do update set isolated = excluded.isolated, net_allow = excluded.net_allow,
			  owner = excluded.owner, disabled = excluded.disabled`,
			ref, f.Slug, f.Isolated || f.Owner != "", net, f.Owner, f.Disabled); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.dropCache(ref)
	names := make([]string, 0, len(snap.Secrets))
	for n := range snap.Secrets {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, nil
}

// parseNetList checks a stored network list.
func parseNetList(list []string) ([]string, error) {
	out := []string{}
	for _, h := range list {
		n, err := runner.NormalizeHost(h)
		if err != nil {
			return nil, errors.New("bad host " + h + " in the network list")
		}
		out = append(out, n)
	}
	return out, nil
}
