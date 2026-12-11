// Package config reads kilerstack settings from the environment.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/names"
)

// Pinned container images. Change them only together with an e2e run.
const (
	ImagePostgres    = "ghcr.io/supabase/postgres:17.12.0.006"
	ImageGoTrue      = "ghcr.io/supabase/gotrue:v2.199.0"
	ImagePostgREST   = "public.ecr.aws/supabase/postgrest:v16.6"
	ImageEdgeRuntime = "public.ecr.aws/supabase/edge-runtime:v1.77.9"
	// ImageFunctions is the builtin Edge Functions runtime (Deno + supervisor),
	// built from images/functions. Used when KILERSTACK_FUNCTIONS=builtin.
	ImageFunctions = "ghcr.io/kilerstack/functions:0.3.1"
)

// Connection budget per project.
const (
	PostgRESTPool = 3
	GoTruePool    = 3
	MaxConns      = 150
)

var instanceRe = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)

// Config holds every setting. Build it with Load.
type Config struct {
	Instance      string // KILERSTACK_INSTANCE: prefix for container, network and volume names
	DataDir       string // KILERSTACK_DATA_DIR
	Listen        string // KILERSTACK_LISTEN: gateway + admin address
	BaseDomain    string // KILERSTACK_BASE_DOMAIN: host mode <ref>.<base_domain>
	PublicURL     string // KILERSTACK_PUBLIC_URL: origin used for path-mode project URLs
	URLScheme     string // KILERSTACK_URL_SCHEME: scheme for host-mode project URLs
	AdminPassword string // KILERSTACK_ADMIN_PASSWORD (generated and stored when empty)
	DBPassword    string // KILERSTACK_DB_PASSWORD (generated and stored when empty)
	PortStart     int    // KILERSTACK_PORT_RANGE first port
	PortEnd       int    // KILERSTACK_PORT_RANGE last port
	SharedBuffers string // KILERSTACK_SHARED_BUFFERS
	InternalURL   string // KILERSTACK_INTERNAL_URL: how containers reach kilerstack
	DockerBin     string // KILERSTACK_DOCKER
	// PostgresImage is the Postgres container image (KILERSTACK_POSTGRES_IMAGE, default ImagePostgres).
	// It applies when an instance is created. A cluster that already exists keeps the data
	// layout of the image that made it: do not change the image of a running instance.
	PostgresImage string
	AuthMode      string // KILERSTACK_AUTH: container (default) or builtin; the default for projects with no mode of their own
	Realtime      string // KILERSTACK_REALTIME: "container" (default) or "builtin" (Go server in this process)
}

// Load reads the environment and fills defaults. Secrets that are not set are
// generated once and stored under DataDir (mode 0600).
func Load() (*Config, error) {
	if err := names.Check(); err != nil {
		return nil, err
	}
	c := &Config{
		Instance:      env("KILERSTACK_INSTANCE", "dev"),
		BaseDomain:    strings.TrimSpace(names.Getenv("KILERSTACK_BASE_DOMAIN")),
		PublicURL:     strings.TrimRight(names.Getenv("KILERSTACK_PUBLIC_URL"), "/"),
		URLScheme:     env("KILERSTACK_URL_SCHEME", "https"),
		AdminPassword: names.Getenv("KILERSTACK_ADMIN_PASSWORD"),
		DBPassword:    names.Getenv("KILERSTACK_DB_PASSWORD"),
		SharedBuffers: env("KILERSTACK_SHARED_BUFFERS", "256MB"),
		InternalURL:   strings.TrimRight(names.Getenv("KILERSTACK_INTERNAL_URL"), "/"),
		DockerBin:     env("KILERSTACK_DOCKER", "docker"),
		PostgresImage: env("KILERSTACK_POSTGRES_IMAGE", ImagePostgres),
		AuthMode:      strings.ToLower(env("KILERSTACK_AUTH", "container")),
		Realtime:      strings.ToLower(env("KILERSTACK_REALTIME", "container")),
	}
	if c.AuthMode != "container" && c.AuthMode != "builtin" {
		return nil, fmt.Errorf("KILERSTACK_AUTH %q: use container or builtin", c.AuthMode)
	}
	if c.Realtime != "container" && c.Realtime != "builtin" {
		return nil, fmt.Errorf("KILERSTACK_REALTIME %q: use container or builtin", c.Realtime)
	}
	if !instanceRe.MatchString(c.Instance) {
		return nil, fmt.Errorf("KILERSTACK_INSTANCE %q: use 1-16 chars, a-z and 0-9, start with a letter", c.Instance)
	}
	var err error
	c.PortStart, c.PortEnd, err = parseRange(env("KILERSTACK_PORT_RANGE", "8000-8999"))
	if err != nil {
		return nil, err
	}
	if c.PortEnd-c.PortStart < 20 {
		return nil, fmt.Errorf("KILERSTACK_PORT_RANGE needs at least 20 ports")
	}
	c.DataDir = names.Getenv("KILERSTACK_DATA_DIR")
	if c.DataDir == "" {
		c.DataDir = filepath.Join("data", c.Instance)
	}
	if c.DataDir, err = filepath.Abs(c.DataDir); err != nil {
		return nil, err
	}
	c.Listen = env("KILERSTACK_LISTEN", fmt.Sprintf("127.0.0.1:%d", c.PortStart))
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return nil, fmt.Errorf("KILERSTACK_LISTEN %q: %w", c.Listen, err)
	}
	return c, nil
}

// EnsureSecrets fills DBPassword and AdminPassword from the data dir, creating
// the files when needed. It also creates DataDir.
func (c *Config) EnsureSecrets() error {
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return err
	}
	var err error
	if c.DBPassword == "" {
		if c.DBPassword, err = storedSecret(filepath.Join(c.DataDir, ".db_password")); err != nil {
			return err
		}
	}
	if c.AdminPassword == "" {
		if c.AdminPassword, err = storedSecret(filepath.Join(c.DataDir, ".admin_password")); err != nil {
			return err
		}
	}
	return nil
}

// RealtimeBuiltin reports whether Realtime runs inside this process
// (KILERSTACK_REALTIME=builtin) instead of in the shared container.
func (c *Config) RealtimeBuiltin() bool { return c.Realtime == "builtin" }

// Name builds a resource name: ks-<instance>-<parts...>.
// The prefix is "gb" when KILERSTACK_LEGACY_NAMES=growbase (see package names).
func (c *Config) Name(parts ...string) string {
	return names.Current().Resource(c.Instance, parts...)
}

// Network is the Docker network of this instance.
func (c *Config) Network() string { return c.Name("net") }

// DBHost is the Postgres container name, used on the Docker network.
func (c *Config) DBHost() string { return c.Name("db") }

// DBPort is the host port (127.0.0.1) published for Postgres.
func (c *Config) DBPort() int { return c.PortStart + 1 }

// FirstProjectPort is the first port the project manager may allocate.
func (c *Config) FirstProjectPort() int { return c.PortStart + 10 }

// ListenPort returns the port part of Listen.
func (c *Config) ListenPort() int {
	_, p, _ := net.SplitHostPort(c.Listen)
	n, _ := strconv.Atoi(p)
	return n
}

// ProjectURL is the public URL a supabase-js client uses for a project.
// Host mode when BaseDomain is set, otherwise path mode (/p/<ref>).
func (c *Config) ProjectURL(ref string) string {
	if c.BaseDomain != "" {
		return fmt.Sprintf("%s://%s.%s", c.URLScheme, ref, c.BaseDomain)
	}
	return c.origin() + "/p/" + ref
}

func (c *Config) origin() string {
	if c.PublicURL != "" {
		return c.PublicURL
	}
	host, port, _ := net.SplitHostPort(c.Listen)
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// InternalBaseURL is how a container reaches kilerstack. gatewayIP is the Docker
// bridge gateway of the instance network (used on Linux when no env override).
func (c *Config) InternalBaseURL(gatewayIP string) string {
	if c.InternalURL != "" {
		return c.InternalURL
	}
	port := strconv.Itoa(c.ListenPort())
	if runtime.GOOS == "darwin" || gatewayIP == "" {
		return "http://" + net.JoinHostPort("host.docker.internal", port)
	}
	return "http://" + net.JoinHostPort(gatewayIP, port)
}

// HostDSN builds a DSN for a DB from the host (as supabase_admin).
func (c *Config) HostDSN(db string) string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword("supabase_admin", c.DBPassword),
		Host:     net.JoinHostPort("127.0.0.1", strconv.Itoa(c.DBPort())),
		Path:     "/" + db,
		RawQuery: "sslmode=disable&application_name=" + names.Current().AppName,
	}
	return u.String()
}

// ContainerDSN builds a DSN usable inside the Docker network.
func (c *Config) ContainerDSN(role, db string) string {
	return c.ContainerDSNWithPassword(role, c.DBPassword, db)
}

// ContainerDSNWithPassword is ContainerDSN for a role that has its own password.
func (c *Config) ContainerDSNWithPassword(role, password, db string) string {
	u := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(role, password),
		Host:   net.JoinHostPort(c.DBHost(), "5432"),
		Path:   "/" + db,
	}
	return u.String()
}

// LoopbackDSN builds a DSN for a role from the host, through the published
// Postgres port. The in-process GoTrue uses it.
func (c *Config) LoopbackDSN(role, db string) string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(role, c.DBPassword),
		Host:     net.JoinHostPort("127.0.0.1", strconv.Itoa(c.DBPort())),
		Path:     "/" + db,
		RawQuery: "sslmode=disable",
	}
	return u.String()
}

func env(k, def string) string {
	if v := strings.TrimSpace(names.Getenv(k)); v != "" {
		return v
	}
	return def
}

func parseRange(s string) (int, int, error) {
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		return 0, 0, fmt.Errorf("KILERSTACK_PORT_RANGE %q: use START-END", s)
	}
	lo, e1 := strconv.Atoi(strings.TrimSpace(a))
	hi, e2 := strconv.Atoi(strings.TrimSpace(b))
	if e1 != nil || e2 != nil || lo < 1024 || hi > 65535 || lo >= hi {
		return 0, 0, fmt.Errorf("KILERSTACK_PORT_RANGE %q is invalid", s)
	}
	return lo, hi, nil
}

func storedSecret(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			return s, nil
		}
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	s := hex.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(s+"\n"), 0o600); err != nil {
		return "", err
	}
	return s, nil
}

// SMTPDefaults returns the shared mail server for every project that has none of its own
// (KILERSTACK_SMTP_HOST, _PORT, _USER, _PASS, _ADMIN_EMAIL, _SENDER_NAME), as GOTRUE_SMTP_* settings.
// It returns nil when no host or no sender address is set. A project's own SMTP settings win.
func SMTPDefaults() map[string]string {
	host := strings.TrimSpace(names.Getenv("KILERSTACK_SMTP_HOST"))
	from := strings.TrimSpace(names.Getenv("KILERSTACK_SMTP_ADMIN_EMAIL"))
	if host == "" || from == "" {
		return nil
	}
	port := strings.TrimSpace(names.Getenv("KILERSTACK_SMTP_PORT"))
	if port == "" {
		port = "587"
	}
	m := map[string]string{
		"GOTRUE_SMTP_HOST":        host,
		"GOTRUE_SMTP_PORT":        port,
		"GOTRUE_SMTP_ADMIN_EMAIL": from,
	}
	if v := names.Getenv("KILERSTACK_SMTP_USER"); v != "" {
		m["GOTRUE_SMTP_USER"] = v
	}
	if v := names.Getenv("KILERSTACK_SMTP_PASS"); v != "" {
		m["GOTRUE_SMTP_PASS"] = v
	}
	if v := strings.TrimSpace(names.Getenv("KILERSTACK_SMTP_SENDER_NAME")); v != "" {
		m["GOTRUE_SMTP_SENDER_NAME"] = v
	}
	return m
}

// WithSMTPDefault returns the auth settings of a project with the shared mail server filled in
// when the project has no SMTP of its own. The input map is not changed.
func WithSMTPDefault(env map[string]string) map[string]string {
	if env["GOTRUE_SMTP_HOST"] != "" {
		return env
	}
	def := SMTPDefaults()
	if def == nil {
		return env
	}
	out := make(map[string]string, len(env)+len(def))
	for k, v := range env {
		out[k] = v
	}
	for k, v := range def {
		out[k] = v
	}
	return out
}
