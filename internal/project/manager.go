// Package project manages projects: one database, one GoTrue and one
// PostgREST container each, plus the metadata that describes them.
package project

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	neturl "net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kilerstack/kilerstack/internal/bootstrap"
	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/dockerx"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/pg"
)

// Status values (desired state of a project).
const (
	StatusCreating = "creating"
	StatusRunning  = "running"
	StatusStopped  = "stopped"
)

// Env scopes in project_env.
const (
	ScopeAuth      = "auth"
	ScopeRest      = "rest"
	ScopeFunctions = "functions"
	// ScopeStorage holds storage settings read per request (STORAGE_QUOTA_MB).
	ScopeStorage = "storage"
)

var (
	refRe    = regexp.MustCompile(`^[a-z][a-z0-9]{3,29}$`)
	envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

	// ErrNotFound is returned for an unknown ref.
	ErrNotFound = errors.New("project not found")
)

// Project is one row of the projects table.
type Project struct {
	Ref        string    `json:"ref"`
	Name       string    `json:"name"`
	DBName     string    `json:"db_name"`
	JWTSecret  string    `json:"jwt_secret"`
	AnonKey    string    `json:"anon_key"`
	ServiceKey string    `json:"service_key"`
	RestPort   int       `json:"rest_port"`
	AuthPort   int       `json:"auth_port"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
	// AuthMode is the effective auth mode: AuthBuiltin (GoTrue inside the
	// kilerstack process) or AuthContainer (one GoTrue container). A project
	// with no stored mode follows Config.AuthMode (KILERSTACK_AUTH).
	AuthMode string `json:"auth_mode"`
	// AuthModeSet reports that the project has its own stored mode.
	AuthModeSet bool `json:"auth_mode_set"`
}

// RestURL is the loopback URL of the project's PostgREST container.
func (p *Project) RestURL() string { return "http://127.0.0.1:" + strconv.Itoa(p.RestPort) }

// AuthURL is the loopback URL of the project's GoTrue container.
func (p *Project) AuthURL() string { return "http://127.0.0.1:" + strconv.Itoa(p.AuthPort) }

const projectCols = `ref, name, db_name, jwt_secret, anon_key, service_key, rest_port, auth_port, status, created_at, coalesce(auth_mode, '')`

func scan(row pgx.Row) (*Project, error) {
	var p Project
	err := row.Scan(&p.Ref, &p.Name, &p.DBName, &p.JWTSecret, &p.AnonKey, &p.ServiceKey, &p.RestPort, &p.AuthPort, &p.Status, &p.CreatedAt, &p.AuthMode)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	p.AuthModeSet = p.AuthMode != ""
	return &p, err
}

// Manager creates, runs and removes projects.
type Manager struct {
	Cfg    *config.Config
	Docker *dockerx.Client
	Meta   *pgxpool.Pool
	Runner *dbschema.Runner
	Log    *slog.Logger

	mu     sync.Mutex  // serializes lifecycle changes inside this process
	authRT AuthRuntime // in-process GoTrue; nil when not compiled in
}

// NewManager builds a manager on a bootstrapped cluster.
func NewManager(c *bootstrap.Cluster) *Manager {
	m := &Manager{Cfg: c.Cfg, Docker: c.Docker, Meta: c.Meta, Runner: c.Runner, Log: c.Log}
	if authRuntimeFactory != nil {
		m.authRT = authRuntimeFactory(m)
	}
	return m
}

// AdminConn opens a superuser connection to a database. Close it after use.
func (m *Manager) AdminConn(ctx context.Context, db string) (*pgx.Conn, error) {
	return pg.Connect(ctx, m.Cfg.HostDSN(db))
}

// ProjectURL is the public URL of a project (what supabase-js uses).
func (m *Manager) ProjectURL(ref string) string { return m.Cfg.ProjectURL(ref) }

// ---- queries ----

// Get returns one project or ErrNotFound.
func (m *Manager) Get(ctx context.Context, ref string) (*Project, error) {
	p, err := scan(m.Meta.QueryRow(ctx, `select `+projectCols+` from projects where ref = $1`, ref))
	if err != nil {
		return nil, err
	}
	m.resolveAuthMode(p)
	return p, nil
}

// List returns all projects, oldest first.
func (m *Manager) List(ctx context.Context) ([]*Project, error) {
	rows, err := m.Meta.Query(ctx, `select `+projectCols+` from projects order by created_at, ref`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Project
	for rows.Next() {
		p, err := scan(rows)
		if err != nil {
			return nil, err
		}
		m.resolveAuthMode(p)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ---- create ----

// CreateOptions describes a new project.
type CreateOptions struct {
	Name string
	// Ref is optional. Empty means a random 20 letter ref.
	Ref string
	// JWTSecret is optional. Pass the secret of a Supabase cloud project to
	// keep its keys and user sessions valid after a migration.
	JWTSecret string
	// ConfirmEmail turns email confirmation on. The default (false) sets
	// GOTRUE_MAILER_AUTOCONFIRM=true because no SMTP server is configured yet.
	ConfirmEmail bool
	// SiteURL and RedirectURLs set GOTRUE_SITE_URL and GOTRUE_URI_ALLOW_LIST
	// (comma separated, wildcards like myapp://** allowed). Mobile deep links
	// such as myapp://callback must be listed, or GoTrue silently falls back
	// to the site URL.
	SiteURL      string
	RedirectURLs string
	// AuthMode is AuthBuiltin, AuthContainer or empty (follow KILERSTACK_AUTH).
	AuthMode string
}

// Create makes a new project and returns it running.
func (m *Manager) Create(ctx context.Context, o CreateOptions) (*Project, error) {
	o.Name = strings.TrimSpace(o.Name)
	if o.Name == "" || len(o.Name) > 64 {
		return nil, errors.New("name is required (max 64 chars)")
	}
	if o.Ref != "" && !refRe.MatchString(o.Ref) {
		return nil, fmt.Errorf("ref %q: use 4-30 chars, a-z and 0-9, start with a letter", o.Ref)
	}
	if o.JWTSecret != "" && len(o.JWTSecret) < 32 {
		return nil, errors.New("jwt secret must have at least 32 chars")
	}
	if o.AuthMode != "" && !validAuthMode(o.AuthMode) {
		return nil, fmt.Errorf("auth mode %q: use %s or %s", o.AuthMode, AuthBuiltin, AuthContainer)
	}

	m.mu.Lock()
	p, err := m.create(ctx, o)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if err := m.runHooks(ctx, "create", snapshot(&createHooks), p, true); err != nil {
		m.Log.Error("create hook failed; rolling back", "ref", p.Ref, "err", err)
		if derr := m.deleteProject(ctx, p, false); derr != nil {
			m.Log.Error("rollback failed", "ref", p.Ref, "err", derr)
		}
		return nil, fmt.Errorf("create hook: %w", err)
	}
	_ = m.runHooks(ctx, "start", snapshot(&startHooks), p, false)
	return p, nil
}

func (m *Manager) create(ctx context.Context, o CreateOptions) (*Project, error) {
	ref := o.Ref
	if ref == "" {
		ref = randomRef()
	}
	secret := o.JWTSecret
	var err error
	if secret == "" {
		if secret, err = NewJWTSecret(); err != nil {
			return nil, err
		}
	}
	anon, err := SignKey(secret, ref, "anon")
	if err != nil {
		return nil, err
	}
	service, err := SignKey(secret, ref, "service_role")
	if err != nil {
		return nil, err
	}
	p := &Project{Ref: ref, Name: o.Name, DBName: "p_" + ref, JWTSecret: secret, AnonKey: anon, ServiceKey: service, Status: StatusCreating,
		AuthMode: o.AuthMode, AuthModeSet: o.AuthMode != ""}
	m.resolveAuthMode(p)

	// Template copy, ports and the meta row form one critical section.
	err = m.Runner.WithLock(ctx, func(ctx context.Context) error {
		var exists bool
		if err := m.Meta.QueryRow(ctx, `select exists(select 1 from projects where ref=$1)`, ref).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("ref %q already exists", ref)
		}
		if p.RestPort, p.AuthPort, err = m.allocPorts(ctx); err != nil {
			return err
		}
		conn, err := m.AdminConn(ctx, "template1")
		if err != nil {
			return err
		}
		defer conn.Close(context.WithoutCancel(ctx))
		m.Log.Info("creating project database", "ref", ref)
		if err := bootstrap.CreateFromTemplate(ctx, conn, p.DBName, bootstrap.TemplateDB); err != nil {
			return fmt.Errorf("create database: %w", err)
		}
		db := pg.QuoteIdent(p.DBName)
		for _, q := range []string{
			"revoke connect on database " + db + " from public",
			"grant connect on database " + db + " to supabase_auth_admin, authenticator, supabase_storage_admin, postgres, supabase_read_only_user",
		} {
			if _, err := conn.Exec(ctx, q); err != nil {
				return err
			}
		}
		tx, err := m.Meta.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		if err := tx.QueryRow(ctx, `insert into projects(ref,name,db_name,jwt_secret,anon_key,service_key,rest_port,auth_port,status,auth_mode)
			values($1,$2,$3,$4,$5,$6,$7,$8,$9,nullif($10,'')) returning created_at`,
			p.Ref, p.Name, p.DBName, p.JWTSecret, p.AnonKey, p.ServiceKey, p.RestPort, p.AuthPort, StatusCreating, o.AuthMode).Scan(&p.CreatedAt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into project_env(ref,scope,key,value) values($1,'auth','GOTRUE_MAILER_AUTOCONFIRM',$2)`,
			ref, strconv.FormatBool(!o.ConfirmEmail)); err != nil {
			return err
		}
		for k, v := range map[string]string{"GOTRUE_SITE_URL": strings.TrimSpace(o.SiteURL), "GOTRUE_URI_ALLOW_LIST": strings.TrimSpace(o.RedirectURLs)} {
			if v == "" {
				continue
			}
			if _, err := tx.Exec(ctx, `insert into project_env(ref,scope,key,value) values($1,'auth',$2,$3)`, ref, k, v); err != nil {
				return err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return m.Runner.RecordProject(ctx, ref)
	})
	if err != nil {
		_ = m.destroyData(ctx, p) // a partial DB may exist
		return nil, err
	}

	if err := m.ensureContainers(ctx, p); err != nil {
		_ = m.teardown(ctx, p)
		return nil, err
	}
	if err := m.waitHealthy(ctx, p, 2*time.Minute); err != nil {
		_ = m.teardown(ctx, p)
		return nil, err
	}
	if _, err := m.Meta.Exec(ctx, `update projects set status=$2 where ref=$1`, ref, StatusRunning); err != nil {
		_ = m.teardown(ctx, p)
		return nil, err
	}
	p.Status = StatusRunning
	m.Log.Info("project created", "ref", ref, "name", p.Name)
	return p, nil
}

// NewRef returns a random 20 letter ref.
func NewRef() string { return randomRef() }

// ValidRef reports whether s can be used as a project ref.
func ValidRef(s string) bool { return refRe.MatchString(s) }

func randomRef() string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return string(b)
}

// allocPorts picks two free loopback ports. Call inside Runner.WithLock.
func (m *Manager) allocPorts(ctx context.Context) (int, int, error) {
	used := map[int]bool{}
	rows, err := m.Meta.Query(ctx, `select rest_port, auth_port from projects`)
	if err != nil {
		return 0, 0, err
	}
	for rows.Next() {
		var a, b int
		if err := rows.Scan(&a, &b); err != nil {
			rows.Close()
			return 0, 0, err
		}
		used[a], used[b] = true, true
	}
	rows.Close()
	var got []int
	for port := m.Cfg.FirstProjectPort(); port <= m.Cfg.PortEnd && len(got) < 2; port++ {
		if used[port] || !portFree(port) {
			continue
		}
		got = append(got, port)
	}
	if len(got) < 2 {
		return 0, 0, fmt.Errorf("no free ports left in %d-%d", m.Cfg.PortStart, m.Cfg.PortEnd)
	}
	return got[0], got[1], nil
}

func portFree(port int) bool {
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	l.Close()
	return true
}

// ---- delete / start / stop ----

// Delete removes a project: hooks, containers, database and metadata.
func (m *Manager) Delete(ctx context.Context, ref string) error {
	p, err := m.Get(ctx, ref)
	if err != nil {
		return err
	}
	return m.deleteProject(ctx, p, true)
}

func (m *Manager) deleteProject(ctx context.Context, p *Project, withHooks bool) error {
	if withHooks {
		_ = m.runHooks(ctx, "delete", snapshot(&deleteHooks), p, false)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.teardown(ctx, p)
}

// teardown removes containers, DB and metadata. The caller holds m.mu.
func (m *Manager) teardown(ctx context.Context, p *Project) error {
	var errs []error
	if m.authRT != nil {
		m.authRT.Remove(p.Ref)
	}
	for _, name := range m.containerNames(p.Ref) {
		if err := m.Docker.Remove(ctx, name); err != nil {
			errs = append(errs, err)
		}
	}
	if err := m.destroyData(ctx, p); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	m.Log.Info("project deleted", "ref", p.Ref)
	return nil
}

// destroyData drops the DB and the metadata rows.
func (m *Manager) destroyData(ctx context.Context, p *Project) error {
	ctx = context.WithoutCancel(ctx)
	return m.Runner.WithLock(ctx, func(ctx context.Context) error {
		conn, err := m.AdminConn(ctx, "template1")
		if err != nil {
			return err
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "drop database if exists "+pg.QuoteIdent(p.DBName)+" with (force)"); err != nil {
			return fmt.Errorf("drop database: %w", err)
		}
		if _, err := m.Meta.Exec(ctx, `delete from projects where ref=$1`, p.Ref); err != nil {
			return err
		}
		return m.Runner.ForgetProject(ctx, p.Ref)
	})
}

// Start starts a stopped project (or repairs a running one).
func (m *Manager) Start(ctx context.Context, ref string) error {
	m.mu.Lock()
	p, err := m.Get(ctx, ref)
	if err == nil {
		err = m.startLocked(ctx, p)
	}
	m.mu.Unlock()
	if err != nil {
		return err
	}
	_ = m.runHooks(ctx, "start", snapshot(&startHooks), p, false)
	return nil
}

func (m *Manager) startLocked(ctx context.Context, p *Project) error {
	if err := m.ensureContainers(ctx, p); err != nil {
		return err
	}
	if err := m.waitHealthy(ctx, p, 2*time.Minute); err != nil {
		return err
	}
	if _, err := m.Meta.Exec(ctx, `update projects set status=$2 where ref=$1`, p.Ref, StatusRunning); err != nil {
		return err
	}
	p.Status = StatusRunning
	return nil
}

// Stop stops the project containers. The database and data stay.
func (m *Manager) Stop(ctx context.Context, ref string) error {
	m.mu.Lock()
	p, err := m.Get(ctx, ref)
	if err == nil {
		err = m.stopLocked(ctx, p)
	}
	m.mu.Unlock()
	if err != nil {
		return err
	}
	_ = m.runHooks(ctx, "stop", snapshot(&stopHooks), p, false)
	return nil
}

func (m *Manager) stopLocked(ctx context.Context, p *Project) error {
	if m.authRT != nil {
		m.authRT.Remove(p.Ref)
	}
	for _, name := range m.containerNames(p.Ref) {
		if err := m.Docker.Stop(ctx, name); err != nil {
			return err
		}
	}
	if _, err := m.Meta.Exec(ctx, `update projects set status=$2 where ref=$1`, p.Ref, StatusStopped); err != nil {
		return err
	}
	p.Status = StatusStopped
	return nil
}

// ---- reconcile ----

// Reconcile makes Docker match the meta DB. Run it when kilerstack starts:
//   - half-created projects are removed;
//   - running projects get missing or outdated containers fixed;
//   - stopped projects get their containers stopped;
//   - containers of unknown projects are removed.
func (m *Manager) Reconcile(ctx context.Context) error {
	projects, err := m.List(ctx)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	var errs []error
	for _, p := range projects {
		known[p.Ref] = true
		switch p.Status {
		case StatusCreating:
			m.Log.Warn("removing half-created project", "ref", p.Ref)
			if err := m.deleteProject(ctx, p, false); err != nil {
				errs = append(errs, err)
			}
		case StatusStopped:
			m.mu.Lock()
			if m.authRT != nil {
				m.authRT.Remove(p.Ref)
			}
			for _, name := range m.containerNames(p.Ref) {
				if err := m.Docker.Stop(ctx, name); err != nil {
					errs = append(errs, err)
				}
			}
			m.mu.Unlock()
		default:
			m.mu.Lock()
			err := m.ensureContainers(ctx, p)
			if err == nil {
				err = m.waitHealthy(ctx, p, time.Minute)
			}
			m.mu.Unlock()
			if err != nil {
				m.Log.Error("reconcile: project is not healthy", "ref", p.Ref, "err", err)
				errs = append(errs, fmt.Errorf("%s: %w", p.Ref, err))
				continue
			}
			_ = m.runHooks(ctx, "start", snapshot(&startHooks), p, false)
		}
	}
	// Orphans: labelled containers whose project is gone.
	orphans, err := m.Docker.ListByLabel(ctx, names.Current().Label("instance"), m.Cfg.Instance)
	if err != nil {
		errs = append(errs, err)
	}
	for _, name := range orphans {
		info, err := m.Docker.Inspect(ctx, name)
		if err != nil || info == nil {
			continue
		}
		ref := info.Labels[names.Current().Label("ref")]
		if ref != "" && !known[ref] {
			m.Log.Warn("removing orphan container", "name", name)
			if err := m.Docker.Remove(ctx, name); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// ---- containers ----

func (m *Manager) containerNames(ref string) []string {
	return []string{m.Cfg.Name(ref, "auth"), m.Cfg.Name(ref, "rest")}
}

// ensureContainers makes the project's services match its settings: it
// creates, recreates (after config drift) or starts the containers. In builtin
// auth mode there is no auth container: GoTrue runs inside this process (see
// AuthRuntime) and a leftover container is removed.
func (m *Manager) ensureContainers(ctx context.Context, p *Project) error {
	authEnv, err := m.ProjectEnv(ctx, p.Ref, ScopeAuth)
	if err != nil {
		return err
	}
	restEnv, err := m.ProjectEnv(ctx, p.Ref, ScopeRest)
	if err != nil {
		return err
	}
	var specs []dockerx.Spec
	if p.AuthMode == AuthBuiltin {
		if m.authRT == nil {
			return errors.New("auth mode builtin is not available in this build")
		}
		if err := m.Docker.Remove(ctx, m.Cfg.Name(p.Ref, "auth")); err != nil {
			return err
		}
		if err := m.authRT.Apply(ctx, p); err != nil {
			return fmt.Errorf("builtin auth: %w", err)
		}
	} else {
		if m.authRT != nil {
			m.authRT.Remove(p.Ref)
		}
		specs = append(specs, m.authSpec(p, authEnv))
	}
	specs = append(specs, m.restSpec(p, restEnv))
	for _, spec := range specs {
		info, err := m.Docker.Inspect(ctx, spec.Name)
		if err != nil {
			return err
		}
		if info != nil && info.Labels[names.Current().Label("cfg")] != spec.Labels[names.Current().Label("cfg")] {
			m.Log.Info("container config changed; recreating", "name", spec.Name)
			if err := m.Docker.Remove(ctx, spec.Name); err != nil {
				return err
			}
			info = nil
		}
		switch {
		case info == nil:
			if err := m.Docker.RunContainer(ctx, spec); err != nil {
				return err
			}
		case !info.Running:
			if err := m.Docker.Start(ctx, spec.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// Settings that kilerstack owns. project_env cannot override them.
var protected = map[string][]string{
	ScopeAuth: {"GOTRUE_DB_", "GOTRUE_JWT_SECRET", "GOTRUE_JWT_AUD", "GOTRUE_JWT_ADMIN_ROLES",
		"GOTRUE_JWT_DEFAULT_GROUP_NAME", "GOTRUE_API_", "API_EXTERNAL_URL", "DATABASE_URL",
		"GOTRUE_MAILER_URLPATHS_", "GOTRUE_MAILER_EXTERNAL_HOSTS", "GOTRUE_JWT_ISSUER"},
	ScopeRest: {"PGRST_DB_URI", "PGRST_JWT_SECRET", "PGRST_DB_POOL", "PGRST_SERVER_", "PGRST_DB_ANON_ROLE", "PGRST_ADMIN_SERVER_"},
}

func isProtected(scope, key string) bool {
	for _, pre := range protected[scope] {
		if strings.HasPrefix(key, pre) {
			return true
		}
	}
	return false
}

func overlay(base, extra map[string]string, scope string) {
	for k, v := range extra {
		if !isProtected(scope, k) {
			base[k] = v
		}
	}
}

func (m *Manager) authSpec(p *Project, extra map[string]string) dockerx.Spec {
	env := m.authEnv(p, extra, false)
	return m.spec(p, "auth", config.ImageGoTrue, env, p.AuthPort, 9999, nil)
}

// AuthEnv returns the GOTRUE_* settings of a project for the in-process
// GoTrue: the same values the container gets, except that the database URL
// uses the host port of Postgres and URLs that point at host.docker.internal
// use loopback.
func (m *Manager) AuthEnv(ctx context.Context, p *Project) (map[string]string, error) {
	extra, err := m.ProjectEnv(ctx, p.Ref, ScopeAuth)
	if err != nil {
		return nil, err
	}
	return m.authEnv(p, extra, true), nil
}

// authEnv builds the GoTrue settings. inProcess selects the host DSN.
func (m *Manager) authEnv(p *Project, extra map[string]string, inProcess bool) map[string]string {
	cfg := m.Cfg
	url := m.ProjectURL(p.Ref)
	// GoTrue builds e-mail links from GOTRUE_MAILER_URLPATHS_*, not from the
	// path of API_EXTERNAL_URL. Without this the links lose /auth/v1 (404).
	verify, extHost := "/auth/v1/verify", ""
	if u, err := neturl.Parse(url); err == nil {
		verify = strings.TrimRight(u.Path, "/") + "/auth/v1/verify"
		extHost = u.Host
	}
	dsn := cfg.ContainerDSN("supabase_auth_admin", p.DBName)
	if inProcess {
		dsn = cfg.LoopbackDSN("supabase_auth_admin", p.DBName)
	}
	env := map[string]string{
		"GOTRUE_MAILER_URLPATHS_CONFIRMATION": verify,
		"GOTRUE_MAILER_URLPATHS_RECOVERY":     verify,
		"GOTRUE_MAILER_URLPATHS_INVITE":       verify,
		"GOTRUE_MAILER_URLPATHS_EMAIL_CHANGE": verify,
		"GOTRUE_MAILER_EXTERNAL_HOSTS":        extHost,
		"GOTRUE_JWT_ISSUER":                   url + "/auth/v1",
		"GOTRUE_API_HOST":                     "0.0.0.0",
		"GOTRUE_API_PORT":                     "9999",
		"API_EXTERNAL_URL":                    url + "/auth/v1",
		"GOTRUE_DB_DRIVER":                    "postgres",
		"GOTRUE_DB_DATABASE_URL":              dsn,
		"GOTRUE_DB_MAX_POOL_SIZE":             strconv.Itoa(config.GoTruePool),
		"GOTRUE_SITE_URL":                     url,
		"GOTRUE_JWT_SECRET":                   p.JWTSecret,
		"GOTRUE_JWT_EXP":                      "3600",
		"GOTRUE_JWT_AUD":                      "authenticated",
		"GOTRUE_JWT_DEFAULT_GROUP_NAME":       "authenticated",
		"GOTRUE_JWT_ADMIN_ROLES":              "service_role",
		"GOTRUE_EXTERNAL_EMAIL_ENABLED":       "true",
		"GOTRUE_MAILER_AUTOCONFIRM":           "true",
		"GOTRUE_DISABLE_SIGNUP":               "false",
		// The gateway always sets X-Forwarded-For (the caller, or the Caddy
		// client chain). Without this header GoTrue limits by the peer address,
		// which is the gateway for every user. "off" in project_env turns it off.
		"GOTRUE_RATE_LIMIT_HEADER": "X-Forwarded-For",
	}
	// The server's shared mail server, under the project's own settings.
	if _, own := extra["GOTRUE_SMTP_HOST"]; !own {
		for k, v := range config.SMTPDefaults() {
			env[k] = v
		}
	}
	overlay(env, extra, ScopeAuth)
	if env["GOTRUE_RATE_LIMIT_HEADER"] == "off" {
		delete(env, "GOTRUE_RATE_LIMIT_HEADER")
	}
	if inProcess {
		hostLoopback(env)
	}
	return env
}

// hostLoopback rewrites host.docker.internal to 127.0.0.1 in the settings that
// carry a host or URL. A container reaches the host by that name; the
// kilerstack process is the host.
func hostLoopback(env map[string]string) {
	for k, v := range env {
		switch {
		case k == "GOTRUE_SMTP_HOST":
			if strings.EqualFold(strings.TrimSpace(v), "host.docker.internal") {
				env[k] = "127.0.0.1"
			}
		case strings.HasPrefix(k, "GOTRUE_MAILER_TEMPLATES_"), strings.HasPrefix(k, "GOTRUE_HOOK_"), strings.HasPrefix(k, "GOTRUE_EXTERNAL_"):
			if u, err := neturl.Parse(v); err == nil && u.Hostname() == "host.docker.internal" {
				if port := u.Port(); port != "" {
					u.Host = net.JoinHostPort("127.0.0.1", port)
				} else {
					u.Host = "127.0.0.1"
				}
				env[k] = u.String()
			}
		}
	}
}

func (m *Manager) restSpec(p *Project, extra map[string]string) dockerx.Spec {
	env := map[string]string{
		"PGRST_DB_URI":                  m.Cfg.ContainerDSN("authenticator", p.DBName),
		"PGRST_DB_SCHEMAS":              "public",
		"PGRST_DB_MAX_ROWS":             "1000", // the Supabase cloud default
		"PGRST_DB_ANON_ROLE":            "anon",
		"PGRST_DB_EXTRA_SEARCH_PATH":    "public,extensions",
		"PGRST_JWT_SECRET":              p.JWTSecret,
		"PGRST_DB_USE_LEGACY_GUCS":      "false",
		"PGRST_DB_POOL":                 strconv.Itoa(config.PostgRESTPool),
		"PGRST_APP_SETTINGS_JWT_SECRET": p.JWTSecret,
		"PGRST_APP_SETTINGS_JWT_EXP":    "3600",
	}
	overlay(env, extra, ScopeRest)
	return m.spec(p, "rest", config.ImagePostgREST, env, p.RestPort, 3000, nil)
}

func (m *Manager) spec(p *Project, role, image string, env map[string]string, hostPort, ctrPort int, args []string) dockerx.Spec {
	ports := []string{fmt.Sprintf("127.0.0.1:%d:%d", hostPort, ctrPort)}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	h.Write([]byte(image + "\x00" + strings.Join(ports, ",")))
	for _, k := range keys {
		h.Write([]byte("\x00" + k + "=" + env[k]))
	}
	return dockerx.Spec{
		Name:    m.Cfg.Name(p.Ref, role),
		Image:   image,
		Network: m.Cfg.Network(),
		Env:     env,
		Ports:   ports,
		Args:    args,
		Labels: map[string]string{
			names.Current().Label("instance"): m.Cfg.Instance,
			names.Current().Label("role"):     role,
			names.Current().Label("ref"):      p.Ref,
			names.Current().Label("cfg"):      hex.EncodeToString(h.Sum(nil)[:8]),
		},
	}
}

// waitHealthy polls GoTrue and PostgREST until both answer. In builtin auth
// mode the in-process GoTrue is checked directly.
func (m *Manager) waitHealthy(ctx context.Context, p *Project, timeout time.Duration) error {
	type check struct{ container, url string }
	var checks []check
	if p.AuthMode == AuthBuiltin {
		if err := m.authRT.Healthy(p.Ref); err != nil {
			return fmt.Errorf("builtin auth is not healthy: %w", err)
		}
	} else {
		checks = append(checks, check{m.Cfg.Name(p.Ref, "auth"), p.AuthURL() + "/health"})
	}
	checks = append(checks, check{m.Cfg.Name(p.Ref, "rest"), p.RestURL() + "/"})
	client := &http.Client{Timeout: 3 * time.Second}
	deadline := time.Now().Add(timeout)
	for _, c := range checks {
		for {
			resp, err := client.Get(c.url)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode < 500 {
					break
				}
			}
			info, ierr := m.Docker.Inspect(ctx, c.container)
			if ierr == nil && (info == nil || (!info.Running && info.Status == "exited")) {
				logs, _ := m.Docker.Logs(ctx, c.container, 15)
				return fmt.Errorf("%s exited during start:\n%s", c.container, logs)
			}
			if time.Now().After(deadline) {
				logs, _ := m.Docker.Logs(ctx, c.container, 15)
				return fmt.Errorf("%s not healthy after %s:\n%s", c.container, timeout, logs)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(700 * time.Millisecond):
			}
		}
	}
	return nil
}

// ---- project_env ----

// ProjectEnv returns the settings of one scope.
func (m *Manager) ProjectEnv(ctx context.Context, ref, scope string) (map[string]string, error) {
	rows, err := m.Meta.Query(ctx, `select key, value from project_env where ref=$1 and scope=$2`, ref, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// SetEnv stores one setting. For scope auth or rest on a running project the
// container is recreated with the new env. An empty value deletes the key.
func (m *Manager) SetEnv(ctx context.Context, ref, scope, key, value string) error {
	return m.SetEnvs(ctx, ref, scope, map[string]string{key: value})
}

// SetEnvs stores several settings of one scope in one step. The container is
// recreated once, not once per key. An empty value deletes the key.
func (m *Manager) SetEnvs(ctx context.Context, ref, scope string, kv map[string]string) error {
	return m.SetEnvsFor(ctx, ref, scope, kv, nil)
}

// EnvTargets names the functions that see a secret of scope functions.
// Functions nil means every function that is not isolated.
type EnvTargets struct{ Functions []string }

// SetEnvsFor is SetEnvs that also sets the target functions of the keys it
// stores (scope functions only). With t nil a new key gets no list and an
// existing key keeps its list.
func (m *Manager) SetEnvsFor(ctx context.Context, ref, scope string, kv map[string]string, t *EnvTargets) error {
	if t != nil && scope != ScopeFunctions {
		return fmt.Errorf("only function secrets can name functions")
	}
	if scope != ScopeAuth && scope != ScopeRest && scope != ScopeFunctions && scope != ScopeStorage {
		return fmt.Errorf("unknown scope %q", scope)
	}
	if scope == ScopeStorage {
		if err := checkStorageEnv(kv); err != nil {
			return err
		}
	}
	for key := range kv {
		if !envKeyRe.MatchString(key) {
			return fmt.Errorf("invalid key %q", key)
		}
		if isProtected(scope, key) {
			return fmt.Errorf("%s is managed by kilerstack", key)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := m.Get(ctx, ref)
	if err != nil {
		return err
	}
	// A schema that does not exist would leave PostgREST unable to start for
	// two minutes, and the bad value would stay. Check before storing.
	if v := kv["PGRST_DB_SCHEMAS"]; scope == ScopeRest && v != "" {
		if err := m.checkSchemas(ctx, p, v); err != nil {
			return err
		}
	}
	prev, err := m.ProjectEnv(ctx, ref, scope)
	if err != nil {
		return err
	}
	tx, err := m.Meta.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	for key, value := range kv {
		if value == "" {
			_, err = tx.Exec(ctx, `delete from project_env where ref=$1 and scope=$2 and key=$3`, ref, scope, key)
		} else if t != nil {
			_, err = tx.Exec(ctx, `insert into project_env(ref,scope,key,value,functions) values($1,$2,$3,$4,$5)
				on conflict (ref,scope,key) do update set value = excluded.value, functions = excluded.functions`,
				ref, scope, key, value, t.Functions)
		} else {
			_, err = tx.Exec(ctx, `insert into project_env(ref,scope,key,value) values($1,$2,$3,$4)
				on conflict (ref,scope,key) do update set value = excluded.value`, ref, scope, key, value)
		}
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if len(kv) == 0 || scope == ScopeFunctions || scope == ScopeStorage || p.Status != StatusRunning {
		return nil
	}
	err = m.ensureContainers(ctx, p)
	if err == nil {
		err = m.waitHealthy(ctx, p, 2*time.Minute)
	}
	if err != nil {
		// Put the old values back so the project is not left broken.
		bg := context.WithoutCancel(ctx)
		for key := range kv {
			if old, had := prev[key]; had {
				_, _ = m.Meta.Exec(bg, `insert into project_env(ref,scope,key,value) values($1,$2,$3,$4)
					on conflict (ref,scope,key) do update set value = excluded.value`, ref, scope, key, old)
			} else {
				_, _ = m.Meta.Exec(bg, `delete from project_env where ref=$1 and scope=$2 and key=$3`, ref, scope, key)
			}
		}
		if rerr := m.ensureContainers(bg, p); rerr == nil {
			_ = m.waitHealthy(bg, p, 2*time.Minute)
		}
		return fmt.Errorf("%w (the previous settings were restored)", err)
	}
	return nil
}

// checkStorageEnv accepts only the known storage keys with valid values.
func checkStorageEnv(kv map[string]string) error {
	for k, v := range kv {
		if k != "STORAGE_QUOTA_MB" {
			return fmt.Errorf("unknown storage setting %q (known: STORAGE_QUOTA_MB)", k)
		}
		if v == "" {
			continue
		}
		if n, err := strconv.ParseInt(v, 10, 64); err != nil || n < 0 || n > 1<<30 {
			return fmt.Errorf("STORAGE_QUOTA_MB must be a whole number of MB (0: no limit), got %q", v)
		}
	}
	return nil
}

// checkSchemas verifies that every schema of a PGRST_DB_SCHEMAS list exists
// in the project database.
func (m *Manager) checkSchemas(ctx context.Context, p *Project, list string) error {
	conn, err := m.AdminConn(ctx, p.DBName)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	for _, name := range strings.Split(list, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			return errors.New("PGRST_DB_SCHEMAS has an empty schema name")
		}
		var ok bool
		if err := conn.QueryRow(ctx, `select exists(select 1 from pg_namespace where nspname = $1)`, name).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("schema %q does not exist in this project", name)
		}
	}
	return nil
}
