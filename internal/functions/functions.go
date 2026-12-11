// Package functions runs Supabase Edge Functions for every project.
//
// One shared edge-runtime container serves all projects. Its
// main worker (edge/main/index.ts) opens a user worker per project function.
//
//	supabase-js  ->  gateway /functions/v1/<slug>  ->  this package (verify_jwt)
//	             ->  edge-runtime /<ref>/<slug>     ->  user worker
//
// Files live in $KILERSTACK_DATA_DIR/functions/<ref>/ in the supabase/functions
// layout (<slug>/index.ts, _shared/, deno.json, import_map.json). The env of
// the function (SUPABASE_* variables and the secrets it may see) travels with
// every request in the internal header X-Gb-Env (base64 JSON); the main worker
// injects it into the user worker and removes the header. No secret is
// written to disk. An isolated function gets only the public SUPABASE_* values
// and its own secrets; the builtin runtime can also limit its network (X-Gb-Net).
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
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/functions/runner"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0300_functions_meta.sql
var metaSQL string

//go:embed sql/0370_functions_settings.sql
var settingsSQL string

//go:embed sql/0380_functions_owner.sql
var ownerSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0300_functions_meta", Target: dbschema.Meta, SQL: metaSQL})
	dbschema.Register(dbschema.Migration{ID: "0370_functions_settings", Target: dbschema.Meta, SQL: settingsSQL})
	dbschema.Register(dbschema.Migration{ID: "0380_functions_owner", Target: dbschema.Meta, SQL: ownerSQL})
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
	// Isolated: the env holds SUPABASE_URL, SUPABASE_ANON_KEY and the secrets
	// that name this function, nothing else (function_settings).
	Isolated bool `json:"isolated"`
	// NetAllow lists the hosts the function may connect to (builtin runtime).
	// nil: any host; empty: no network.
	NetAllow []string `json:"net_allow"`
	// Owner is the plugin that deployed the function ("" for a normal one).
	Owner string `json:"owner,omitempty"`
	// Disabled functions answer 503 (a disabled plugin).
	Disabled bool `json:"disabled,omitempty"`
}

// fnCols reads a Function from functions f left join function_settings fs.
const fnCols = `f.slug, f.verify_jwt, f.version, f.deployed_at, coalesce(fs.isolated, false), fs.net_allow, fs.net_allow is null,
	coalesce(fs.owner, ''), coalesce(fs.disabled, false)`

const fnFrom = `functions f left join function_settings fs on fs.ref = f.ref and fs.slug = f.slug`

func (f *Function) scan(row pgx.Row) error {
	var noList bool
	if err := row.Scan(&f.Slug, &f.VerifyJWT, &f.Version, &f.DeployedAt, &f.Isolated, &f.NetAllow, &noList, &f.Owner, &f.Disabled); err != nil {
		return err
	}
	if noList {
		f.NetAllow = nil
	} else if f.NetAllow == nil {
		f.NetAllow = []string{}
	}
	return nil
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
	envs    map[string]*envEntry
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

// envState is the env of one function, ready to send.
type envState struct {
	hash   string   // changes when any variable changes
	header string   // base64 of the JSON object, the X-Gb-Env value
	net    []string // hosts an owned function may reach besides its list (OwnerEnv.Net)
	uiOnly bool     // a plugin UI function: only CallOwned runs it (OwnerEnv.UIOnly)
}

// envEntry is what a project's functions share: the SUPABASE_* values and the
// secrets. The env of each function is built from it once and kept in built.
type envEntry struct {
	base    baseEnv
	secrets []secret
	built   map[string]envState // by function slug and isolation; guarded by cacheMu
	expires time.Time
}

// baseEnv holds the SUPABASE_* values of a project.
type baseEnv struct {
	url, anonKey, serviceKey, dbURL string
}

// secret is one function secret. functions nil: every function that is not
// isolated sees it; a list: only the functions it names.
type secret struct {
	name, value string
	functions   []string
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
			envs:    map[string]*envEntry{},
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
	err := f.scan(s.m.Meta.QueryRow(ctx, `select `+fnCols+` from `+fnFrom+` where f.ref=$1 and f.slug=$2`, ref, slug))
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
	rows, err := s.m.Meta.Query(ctx, `select `+fnCols+` from `+fnFrom+` where f.ref=$1 order by f.slug`, ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Function{}
	for rows.Next() {
		f := Function{Ref: ref}
		if err := f.scan(rows); err != nil {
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

// ---- function env ----

// functionEnv returns the env of one function. The project part (SUPABASE_*
// values and secrets) is read from the meta DB at most once per cacheTTL; the
// env of each function is built from it once. A worker keeps the env it was
// created with, so the hash goes into the version token and a change opens a
// new worker.
func (s *Service) functionEnv(ctx context.Context, p *project.Project, f *Function) (envState, error) {
	if f.Owner != "" {
		return s.ownedEnv(ctx, p, f)
	}
	if !f.Isolated {
		// The DB login of this project only, never the cluster-wide postgres role (dbrole.go).
		if err := s.ensureDBRole(ctx, p); err != nil {
			return envState{}, fmt.Errorf("functions DB login: %w", err)
		}
	}
	e, err := s.projectEnv(ctx, p)
	if err != nil {
		return envState{}, err
	}
	key := f.Slug + "\x00" + strconv.FormatBool(f.Isolated)
	s.cacheMu.Lock()
	st, ok := e.built[key]
	s.cacheMu.Unlock()
	if ok {
		return st, nil
	}
	st, err = encodeEnv(buildEnv(e.base, e.secrets, f.Slug, f.Isolated))
	if err != nil {
		return envState{}, err
	}
	s.cacheMu.Lock()
	if len(e.built) < 4096 {
		e.built[key] = st
	}
	s.cacheMu.Unlock()
	return st, nil
}

// projectEnv returns the cached project part of the env.
func (s *Service) projectEnv(ctx context.Context, p *project.Project) (*envEntry, error) {
	s.cacheMu.Lock()
	e, ok := s.envs[p.Ref]
	s.cacheMu.Unlock()
	if ok && time.Now().Before(e.expires) {
		return e, nil
	}
	s.envMu.Lock()
	defer s.envMu.Unlock()
	s.cacheMu.Lock()
	e, ok = s.envs[p.Ref]
	gen := s.gen[p.Ref]
	s.cacheMu.Unlock()
	if ok && time.Now().Before(e.expires) {
		return e, nil // another request refreshed it while we waited
	}
	secrets, err := s.loadSecrets(ctx, p.Ref)
	if err != nil {
		return nil, err
	}
	e = &envEntry{
		base: baseEnv{
			url:        s.internalProjectURL(ctx, p.Ref),
			anonKey:    p.AnonKey,
			serviceKey: p.ServiceKey,
			dbURL:      s.dbURL(p),
		},
		secrets: secrets,
		built:   map[string]envState{},
		expires: time.Now().Add(cacheTTL),
	}
	s.cacheMu.Lock()
	if s.gen[p.Ref] == gen { // no secret or deploy change since we read the DB
		s.envs[p.Ref] = e
	}
	s.cacheMu.Unlock()
	return e, nil
}

// loadSecrets reads the function secrets of a project with their target functions.
func (s *Service) loadSecrets(ctx context.Context, ref string) ([]secret, error) {
	rows, err := s.m.Meta.Query(ctx,
		`select key, value, functions from project_env where ref=$1 and scope=$2 order by key`, ref, project.ScopeFunctions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []secret
	for rows.Next() {
		var sc secret
		if err := rows.Scan(&sc.name, &sc.value, &sc.functions); err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// secretVisible reports whether a function sees a secret. A secret with a list
// is seen only by the functions it names (isolated or not), so a list never
// leaks to the other functions. A secret without a list is seen by every
// function that is not isolated (the behaviour before function lists).
func secretVisible(sc secret, slug string, isolated bool) bool {
	if sc.functions != nil {
		return contains(sc.functions, slug)
	}
	return !isolated
}

// buildEnv is the env of one function. An isolated function gets the public
// SUPABASE_* values and its own secrets only.
func buildEnv(b baseEnv, secrets []secret, slug string, isolated bool) map[string]string {
	env := map[string]string{}
	for _, sc := range secrets {
		if !reservedSecret(sc.name) && !pluginSecret(sc.name) && secretVisible(sc, slug, isolated) {
			env[sc.name] = sc.value
		}
	}
	env["SUPABASE_URL"] = b.url
	env["SUPABASE_ANON_KEY"] = b.anonKey
	if !isolated {
		env["SUPABASE_SERVICE_ROLE_KEY"] = b.serviceKey
		env["SUPABASE_DB_URL"] = b.dbURL
	}
	return env
}

// encodeEnv makes the X-Gb-Env value and its hash.
func encodeEnv(env map[string]string) (envState, error) {
	body, err := json.Marshal(env) // map keys are sorted: stable bytes
	if err != nil {
		return envState{}, err
	}
	sum := sha256.Sum256(body)
	return envState{hash: hex.EncodeToString(sum[:]), header: base64.StdEncoding.EncodeToString(body)}, nil
}

// netHeader is the X-Gb-Net value of a function in builtin mode ("" for any
// host). An isolated function always has a list (none set: no network), and
// its list gets the host of SUPABASE_URL, so supabase-js inside it works.
func netHeader(allow []string, selfURL string, isolated bool) string {
	if isolated && allow == nil {
		allow = []string{}
	}
	if allow == nil {
		return ""
	}
	hosts := append(make([]string, 0, len(allow)+1), allow...)
	if isolated {
		if u, err := url.Parse(selfURL); err == nil && u.Host != "" {
			if h, err := runner.NormalizeHost(u.Host); err == nil && !contains(hosts, h) {
				hosts = append(hosts, h)
			}
		}
	}
	return runner.EncodeNet(hosts)
}

// versionToken names what a worker was started with: the deploy, the env and
// the network list. A new token replaces the worker.
func versionToken(f *Function, env envState, net string) string {
	t := f.token() + "." + env.hash[:8]
	if net != "" {
		sum := sha256.Sum256([]byte(net))
		t += "." + hex.EncodeToString(sum[:4])
	}
	return t
}

// reservedSecret reports names a user cannot set: SUPABASE_* is owned by kilerstack.
func reservedSecret(k string) bool { return strings.HasPrefix(strings.ToUpper(k), "SUPABASE_") }

// pluginSecret reports names that belong to plugins (PLUGIN_*): only the
// functions of the plugin see them, and only the plugin API sets them.
func pluginSecret(k string) bool { return strings.HasPrefix(strings.ToUpper(k), "PLUGIN_") }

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
