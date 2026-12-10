// Package functions runs Supabase Edge Functions for every project.
//
// One shared edge-runtime container serves all projects. Its
// main worker (edge/main/index.ts) opens a user worker per project function.
//
//	supabase-js  ->  gateway /functions/v1/<slug>  ->  this package (verify_jwt)
//	             ->  edge-runtime /<ref>/<slug>     ->  user worker
//
// Files live in $KILERSTACK_DATA_DIR/functions/<ref>/ in the supabase/functions
// layout (<slug>/index.ts, _shared/, deno.json, import_map.json). The
// project's SUPABASE_* variables and secrets travel with every request in the
// internal header X-Gb-Env (base64 JSON); the main worker injects them into
// the user worker and removes the header. No secret is written to disk.
//
// The admin API deploys a tar.gz, lists, deletes functions and sets secrets.
// See README.md in this directory.
package functions

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0300_functions_meta.sql
var metaSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0300_functions_meta", Target: dbschema.Meta, SQL: metaSQL})
	project.OnProjectStart(func(ctx context.Context, m *project.Manager, p *project.Project) error {
		return shared(m).onStart(ctx, p)
	})
	project.OnProjectDelete(func(ctx context.Context, m *project.Manager, p *project.Project) error {
		return shared(m).onDelete(ctx, p)
	})
}

// Function is one deployed function.
type Function struct {
	Ref        string    `json:"-"`
	Slug       string    `json:"slug"`
	VerifyJWT  bool      `json:"verify_jwt"`
	Version    int       `json:"version"`
	DeployedAt time.Time `json:"deployed_at"`
}

// token changes on every deploy. The main worker opens a fresh user worker
// when it sees a new token (also after delete + deploy of the same slug).
func (f *Function) token() string {
	return strconv.Itoa(f.Version) + "-" + strconv.FormatInt(f.DeployedAt.UnixMicro(), 10)
}

// Service holds the state shared by the gateway handler, the admin API and
// the project hooks of one kilerstack process.
type Service struct {
	m      *project.Manager
	dir    string // $KILERSTACK_DATA_DIR/functions
	limits limits
	// builtin is KILERSTACK_FUNCTIONS=builtin: Deno workers under the kilerstack
	// supervisor (runtime_builtin.go) instead of the shared edge-runtime container.
	builtin bool

	envMu   sync.Mutex // serializes projectEnv: read DB, fill cache
	rtMu    sync.Mutex // serializes container create/start
	ready   atomic.Bool
	port    atomic.Int32 // host port of the edge-runtime container
	gwIP    atomic.Value // string: Docker bridge gateway of the instance network
	deploy  sync.Mutex   // one deploy at a time
	cacheMu sync.Mutex
	fns     map[string]fnEntry
	envs    map[string]envEntry
	gen     map[string]uint64 // per ref: bumped by dropCache, so a slow projectEnv cannot cache stale data
	metrics *fnMetrics        // invocation counters (metrics_counter.go)

	// sigKey signs the internal headers for the runtime (runner/sign.go). It is
	// derived from the cluster DB password, so it is stable across restarts.
	sigKey []byte
	// dbRoles maps a ref to the time its functions DB login was last checked (dbrole.go).
	dbRoles sync.Map
	roleMu  sync.Mutex
}

type fnEntry struct {
	f       *Function // nil: not found
	expires time.Time
}

// envState is the env of a project's functions, ready to send.
type envState struct {
	hash   string // changes when any variable changes
	header string // base64 of the JSON object, the X-Gb-Env value
}

type envEntry struct {
	envState
	expires time.Time
}

var (
	svcOnce sync.Once
	svc     *Service
)

// shared returns the process-wide service.
func shared(m *project.Manager) *Service {
	svcOnce.Do(func() {
		svc = &Service{
			m:       m,
			dir:     filepath.Join(m.Cfg.DataDir, "functions"),
			limits:  loadLimits(),
			builtin: builtinMode(m),
			fns:     map[string]fnEntry{},
			envs:    map[string]envEntry{},
			gen:     map[string]uint64{},
			metrics: newMetrics(),
			sigKey:  []byte(deriveSecret(m.Cfg.DBPassword, "kilerstack/functions-gateway-signing/v1")),
		}
	})
	return svc
}

const cacheTTL = 2 * time.Second

// MaxSecretsBytes caps the names and values of all secrets of one project
// (they are sent in the X-Gb-Env header of each request).
const MaxSecretsBytes = 32 << 10

// ---- metadata ----

// lookup returns the function or nil when it is not deployed.
func (s *Service) lookup(ctx context.Context, ref, slug string) (*Function, error) {
	key := ref + "/" + slug
	s.cacheMu.Lock()
	e, ok := s.fns[key]
	gen := s.gen[ref]
	s.cacheMu.Unlock()
	if ok && time.Now().Before(e.expires) {
		return e.f, nil
	}
	f := &Function{Ref: ref}
	err := s.m.Meta.QueryRow(ctx,
		`select slug, verify_jwt, version, deployed_at from functions where ref=$1 and slug=$2`, ref, slug).
		Scan(&f.Slug, &f.VerifyJWT, &f.Version, &f.DeployedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		f, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.cacheMu.Lock()
	if s.gen[ref] == gen {
		if len(s.fns) > 4096 {
			s.fns = map[string]fnEntry{}
		}
		s.fns[key] = fnEntry{f: f, expires: time.Now().Add(cacheTTL)}
	}
	s.cacheMu.Unlock()
	return f, nil
}

func (s *Service) list(ctx context.Context, ref string) ([]Function, error) {
	rows, err := s.m.Meta.Query(ctx,
		`select slug, verify_jwt, version, deployed_at from functions where ref=$1 order by slug`, ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Function{}
	for rows.Next() {
		f := Function{Ref: ref}
		if err := rows.Scan(&f.Slug, &f.VerifyJWT, &f.Version, &f.DeployedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Service) dropCache(ref string) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	for k := range s.fns {
		if strings.HasPrefix(k, ref+"/") {
			delete(s.fns, k)
		}
	}
	delete(s.envs, ref)
	s.gen[ref]++
}

// ---- project env file ----

// projectEnv builds the env of a project's functions: SUPABASE_* variables and
// the secrets (project_env, scope functions). It reads the meta DB at most once
// per cacheTTL. A user worker keeps the env it was created with, so the hash
// goes into the version token and a change opens a new worker.
func (s *Service) projectEnv(ctx context.Context, p *project.Project) (envState, error) {
	s.cacheMu.Lock()
	e, ok := s.envs[p.Ref]
	s.cacheMu.Unlock()
	if ok && time.Now().Before(e.expires) {
		return e.envState, nil
	}
	s.envMu.Lock()
	defer s.envMu.Unlock()
	s.cacheMu.Lock()
	e, ok = s.envs[p.Ref]
	gen := s.gen[p.Ref]
	s.cacheMu.Unlock()
	if ok && time.Now().Before(e.expires) {
		return e.envState, nil // another request refreshed it while we waited
	}
	secrets, err := s.m.ProjectEnv(ctx, p.Ref, project.ScopeFunctions)
	if err != nil {
		return envState{}, err
	}
	env := map[string]string{}
	for k, v := range secrets {
		if !reservedSecret(k) {
			env[k] = v
		}
	}
	// The DB login of this project only, never the cluster-wide postgres role (dbrole.go).
	if err := s.ensureDBRole(ctx, p); err != nil {
		return envState{}, fmt.Errorf("functions DB login: %w", err)
	}
	env["SUPABASE_URL"] = s.internalProjectURL(ctx, p.Ref)
	env["SUPABASE_ANON_KEY"] = p.AnonKey
	env["SUPABASE_SERVICE_ROLE_KEY"] = p.ServiceKey
	env["SUPABASE_DB_URL"] = s.dbURL(p)
	body, err := json.Marshal(env) // map keys are sorted: stable bytes
	if err != nil {
		return envState{}, err
	}
	sum := sha256.Sum256(body)
	st := envState{hash: hex.EncodeToString(sum[:]), header: base64.StdEncoding.EncodeToString(body)}
	s.cacheMu.Lock()
	if s.gen[p.Ref] == gen { // no secret or deploy change since we read the DB
		s.envs[p.Ref] = envEntry{envState: st, expires: time.Now().Add(cacheTTL)}
	}
	s.cacheMu.Unlock()
	return st, nil
}

// reservedSecret reports names a user cannot set: SUPABASE_* is owned by kilerstack.
func reservedSecret(k string) bool { return strings.HasPrefix(strings.ToUpper(k), "SUPABASE_") }

// internalProjectURL is the URL a function uses to reach its own project. It
// goes through the kilerstack gateway in path mode, which works in both URL modes
// and needs no Host header: KILERSTACK_INTERNAL_URL (or host.docker.internal on
// macOS, the Docker bridge gateway IP on Linux) + /p/<ref>.
func (s *Service) internalProjectURL(ctx context.Context, ref string) string {
	return s.m.Cfg.InternalBaseURL(s.gatewayIP(ctx)) + "/p/" + ref
}

func (s *Service) gatewayIP(ctx context.Context) string {
	if ip, _ := s.gwIP.Load().(string); ip != "" {
		return ip
	}
	ip, err := s.m.Docker.NetworkGateway(ctx, s.m.Cfg.Network())
	if err != nil {
		return ""
	}
	if ip != "" {
		s.gwIP.Store(ip)
	}
	return ip
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(name)
		return errors.Join(werr, cerr)
	}
	if err := os.Chmod(name, mode); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// ---- project hooks ----

// onStart runs when a project becomes running (also at kilerstack boot). It
// starts the runtime when the project has functions.
func (s *Service) onStart(ctx context.Context, p *project.Project) error {
	s.dropCache(p.Ref)
	s.dbRoles.Delete(p.Ref) // a new project (or a restore under an old ref) gets its login checked again
	fns, err := s.list(ctx, p.Ref)
	if err != nil || len(fns) == 0 {
		return err
	}
	// Do not hold up kilerstack start (reconcile runs this hook): the runtime
	// starts in the background, and a request that comes first waits for it.
	go func() {
		if err := s.EnsureRuntime(context.Background()); err != nil {
			s.m.Log.Warn("functions: start runtime", "err", err)
		}
	}()
	return nil
}

// onDelete removes the files of a project. The meta rows go with the project row.
func (s *Service) onDelete(ctx context.Context, p *project.Project) error {
	s.dropCache(p.Ref)
	s.metrics.forget(p.Ref, "")
	roleErr := s.dropDBRole(ctx, p)
	return errors.Join(os.RemoveAll(filepath.Join(s.dir, p.Ref)), roleErr)
}

func (s *Service) projectDir(ref string) string { return filepath.Join(s.dir, ref) }

var errNoRuntime = fmt.Errorf("edge runtime is not available")
