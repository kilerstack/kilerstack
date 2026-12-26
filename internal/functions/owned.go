package functions

// Functions that belong to an owner: a plugin (internal/plugin). The owner
// deploys, disables and removes them through this file. The functions API
// refuses to change, redeploy or delete them, so a plugin function cannot be
// turned into a normal one that sees the service key.
//
// An owned function is always isolated. Its env holds SUPABASE_URL,
// SUPABASE_ANON_KEY, the owner's secrets that name the function and what the
// owner adds (OwnerEnv: SUPABASE_DB_URL of the plugin login, settings).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/project"
)

// OwnedFunction is one function an owner deploys.
type OwnedFunction struct {
	Slug      string
	Dir       string // directory that holds the entrypoint (copied, not moved)
	VerifyJWT bool
	NetAllow  []string // hosts the function may reach; never nil
}

// OwnerEnv is what the owner adds to the env of its functions.
type OwnerEnv struct {
	Env map[string]string // for example SUPABASE_DB_URL and settings
	// Net lists hosts the function may reach on top of its own list (the database).
	Net []string
	// SecretPrefix: only secrets whose name starts with it (and whose list
	// names the function) reach the function.
	SecretPrefix string
	// UIOnly lists functions (by name) that only the owner calls (CallOwned):
	// the gateway answers 404 for them.
	UIOnly []string
}

// OwnerEnvFunc returns the OwnerEnv of an owner in a project.
type OwnerEnvFunc func(ctx context.Context, m *project.Manager, p *project.Project, owner string) (*OwnerEnv, error)

var ownerEnvFn OwnerEnvFunc

// SetOwnerEnv installs the owner env provider. Call it from init().
func SetOwnerEnv(f OwnerEnvFunc) { ownerEnvFn = f }

// Builtin reports whether the builtin runtime runs functions (KILERSTACK_FUNCTIONS=builtin).
func Builtin(m *project.Manager) bool { return shared(m).builtin }

// DropCache forgets the cached env of a project, so the next request uses new values.
func DropCache(m *project.Manager, ref string) { shared(m).dropCache(ref) }

// OwnerOf returns the owner of a function ("" for a normal function) and
// whether the function exists.
func OwnerOf(ctx context.Context, m *project.Manager, ref, slug string) (owner string, exists bool, err error) {
	f, err := shared(m).lookupFresh(ctx, ref, slug)
	if err != nil || f == nil {
		return "", false, err
	}
	return f.Owner, true, nil
}

func (s *Service) lookupFresh(ctx context.Context, ref, slug string) (*Function, error) {
	f := &Function{Ref: ref}
	err := f.scan(s.m.Meta.QueryRow(ctx, `select `+fnCols+` from `+fnFrom+` where f.ref=$1 and f.slug=$2`, ref, slug))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}

// ownedSlugs maps the owned functions of a project to their owner.
func (s *Service) ownedSlugs(ctx context.Context, ref string) (map[string]string, error) {
	rows, err := s.m.Meta.Query(ctx, `select slug, owner from function_settings where ref=$1 and owner is not null`, ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var slug, owner string
		if err := rows.Scan(&slug, &owner); err != nil {
			return nil, err
		}
		out[slug] = owner
	}
	return out, rows.Err()
}

// DeployOwned makes the functions of an owner exactly fns: it copies their
// files into the project, records them as isolated functions of the owner
// with their network lists, and removes owned functions that are not in fns.
// A function name that a normal function or another owner uses is refused.
func DeployOwned(ctx context.Context, m *project.Manager, ref, owner string, fns []OwnedFunction) error {
	s := shared(m)
	s.deploy.Lock()
	defer s.deploy.Unlock()
	owned, err := s.ownedSlugs(ctx, ref)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, f := range fns {
		if !ValidSlug(f.Slug) || f.NetAllow == nil {
			return fmt.Errorf("bad owned function %q", f.Slug)
		}
		if o, ok := owned[f.Slug]; ok && o != owner {
			return fmt.Errorf("function %s belongs to plugin %s", f.Slug, o)
		}
		if _, ok := owned[f.Slug]; !ok {
			if _, exists, err := OwnerOf(ctx, m, ref, f.Slug); err != nil {
				return err
			} else if exists {
				return fmt.Errorf("function %s already exists in the project (deployed without a plugin); delete or rename it first", f.Slug)
			}
		}
		keep[f.Slug] = true
	}
	dst := s.projectDir(ref)
	stage := filepath.Join(s.dir, ".staging")
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, f := range fns {
		tmp, err := os.MkdirTemp(stage, ref+"-"+f.Slug+"-")
		if err != nil {
			return err
		}
		err = copyDir(f.Dir, tmp)
		if err == nil {
			target := filepath.Join(dst, f.Slug)
			if err = os.RemoveAll(target); err == nil {
				err = os.Rename(tmp, target)
			}
		}
		if err != nil {
			os.RemoveAll(tmp)
			return err
		}
	}
	tx, err := m.Meta.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	for _, f := range fns {
		if _, err := tx.Exec(ctx, `insert into functions(ref, slug, verify_jwt) values($1,$2,$3)
			on conflict (ref, slug) do update set verify_jwt = excluded.verify_jwt,
			  version = functions.version + 1, deployed_at = now()`, ref, f.Slug, f.VerifyJWT); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into function_settings(ref, slug, isolated, net_allow, owner) values($1,$2,true,$3,$4)
			on conflict (ref, slug) do update set isolated = true, net_allow = excluded.net_allow, owner = excluded.owner`,
			ref, f.Slug, f.NetAllow, owner); err != nil {
			return err
		}
	}
	var gone []string
	for slug, o := range owned {
		if o == owner && !keep[slug] {
			gone = append(gone, slug)
		}
	}
	if _, err := tx.Exec(ctx, `delete from functions where ref=$1 and slug = any($2)`, ref, gone); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, slug := range gone {
		_ = os.RemoveAll(filepath.Join(dst, slug))
		s.metrics.forget(ref, slug)
	}
	s.dropCache(ref)
	go func() {
		if err := s.EnsureRuntime(context.Background()); err != nil {
			s.m.Log.Warn("functions: start runtime", "err", err)
		}
	}()
	return nil
}

// RemoveOwned deletes every function of an owner: rows and files.
func RemoveOwned(ctx context.Context, m *project.Manager, ref, owner string) error {
	return DeployOwned(ctx, m, ref, owner, nil)
}

// SetOwnedDisabled turns the functions of an owner off (503) or on.
func SetOwnedDisabled(ctx context.Context, m *project.Manager, ref, owner string, disabled bool) error {
	if _, err := m.Meta.Exec(ctx, `update function_settings set disabled=$3 where ref=$1 and owner=$2`, ref, owner, disabled); err != nil {
		return err
	}
	shared(m).dropCache(ref)
	return nil
}

// ownedEnv builds the env of an owned function: isolated, the owner's
// secrets that name it, and what the owner adds.
func (s *Service) ownedEnv(ctx context.Context, p *project.Project, f *Function) (envState, error) {
	if ownerEnvFn == nil {
		return envState{}, errors.New("no provider for the env of plugin functions")
	}
	e, err := s.projectEnv(ctx, p)
	if err != nil {
		return envState{}, err
	}
	key := f.Slug + "\x00owner:" + f.Owner
	s.cacheMu.Lock()
	st, ok := e.built[key]
	s.cacheMu.Unlock()
	if ok {
		return st, nil
	}
	oe, err := ownerEnvFn(ctx, s.m, p, f.Owner)
	if err != nil {
		return envState{}, fmt.Errorf("env of plugin %s: %w", f.Owner, err)
	}
	env := map[string]string{"SUPABASE_URL": e.base.url, "SUPABASE_ANON_KEY": e.base.anonKey}
	for _, sc := range e.secrets {
		if oe.SecretPrefix != "" && strings.HasPrefix(sc.name, oe.SecretPrefix) && sc.functions != nil && contains(sc.functions, f.Slug) {
			env[sc.name] = sc.value
		}
	}
	for k, v := range oe.Env {
		if k == "SUPABASE_SERVICE_ROLE_KEY" {
			continue // never, whatever the owner says
		}
		env[k] = v
	}
	st, err = encodeEnv(env)
	if err != nil {
		return envState{}, err
	}
	st.net = oe.Net
	st.uiOnly = contains(oe.UIOnly, f.Slug)
	s.cacheMu.Lock()
	if len(e.built) < 4096 {
		e.built[key] = st
	}
	s.cacheMu.Unlock()
	return st, nil
}

// copyDir copies the regular files of a directory tree; links are refused.
func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		t := filepath.Join(dst, rel)
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			if err := os.MkdirAll(t, 0o755); err != nil {
				return err
			}
			// dst comes from MkdirTemp (0700): the runtime runs as another user and must read it.
			return os.Chmod(t, 0o755)
		case !info.Mode().IsRegular():
			return fmt.Errorf("%s is not a regular file", rel)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(t, b, 0o644)
	})
}
