package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/kilerstack/kilerstack/internal/dbschema"
)

// Auth modes. A project runs GoTrue either as a container of its own or as an
// instance inside the kilerstack process. Both use the same tables in the
// project database, so users, sessions and refresh tokens survive a switch.
const (
	AuthContainer = "container"
	AuthBuiltin   = "builtin"
)

func init() {
	dbschema.Register(dbschema.Migration{
		ID:     "0010_projects_auth_mode",
		Target: dbschema.Meta,
		SQL:    `alter table projects add column if not exists auth_mode text`,
	})
}

func validAuthMode(s string) bool { return s == AuthContainer || s == AuthBuiltin }

// resolveAuthMode sets p.AuthMode to the stored mode, or to the global
// default (KILERSTACK_AUTH) when the project has none.
func (m *Manager) resolveAuthMode(p *Project) {
	if validAuthMode(p.AuthMode) {
		return
	}
	p.AuthMode = AuthContainer
	if m.Cfg.AuthMode == AuthBuiltin {
		p.AuthMode = AuthBuiltin
	}
}

// AuthEnvConfigured returns the GOTRUE_* settings a container of the project
// would get. It is the same set the in-process GoTrue gets (that one has
// loopback host names and a host database URL instead). Callers must not show
// secrets from it.
func (m *Manager) AuthEnvConfigured(ctx context.Context, p *Project) (map[string]string, error) {
	extra, err := m.ProjectEnv(ctx, p.Ref, ScopeAuth)
	if err != nil {
		return nil, err
	}
	return m.authEnv(p, extra, false), nil
}

// AuthRuntime runs GoTrue inside the kilerstack process, one instance per
// project. The auth package registers it with RegisterAuthRuntime.
type AuthRuntime interface {
	// Apply makes the instance match the project's settings: migrates the
	// database, starts the instance, or swaps it when the settings changed.
	// It is idempotent and cheap when nothing changed.
	Apply(ctx context.Context, p *Project) error
	// Handler returns the API of the project, applying changed settings
	// first. Paths are relative to /auth/v1 (for example "/token").
	Handler(ctx context.Context, p *Project) (http.Handler, error)
	// Remove stops the instance. It is a no-op when none runs.
	Remove(ref string)
	// Healthy reports whether the instance of ref runs.
	Healthy(ref string) error
	// Logs returns the last lines the instance logged.
	Logs(ref string, tail int) string
	// LogsTimed is Logs with an RFC 3339 timestamp before each line, the
	// format of `docker logs --timestamps`.
	LogsTimed(ref string) string
	// Running lists the refs with a running instance.
	Running() []string
}

var authRuntimeFactory func(*Manager) AuthRuntime

// RegisterAuthRuntime sets the in-process auth runtime. Call it from init().
func RegisterAuthRuntime(f func(*Manager) AuthRuntime) { authRuntimeFactory = f }

// AuthRuntime returns the in-process auth runtime, or nil when this build has none.
func (m *Manager) AuthRuntime() AuthRuntime { return m.authRT }

// AuthState is the state of the auth service of p: "running", "stopped" or
// "missing" for a builtin project, so callers do not read Docker for it.
func (m *Manager) AuthState(p *Project) string {
	if m.authRT == nil {
		return "missing"
	}
	if err := m.authRT.Healthy(p.Ref); err != nil {
		if p.Status == StatusStopped {
			return "exited"
		}
		return "missing"
	}
	return "running"
}

// SetAuthMode stores the auth mode of a project and applies it. mode is
// AuthBuiltin, AuthContainer or "" / "default" (follow KILERSTACK_AUTH). A
// running project switches at once; when the new mode does not become healthy,
// the old one is restored.
func (m *Manager) SetAuthMode(ctx context.Context, ref, mode string) (*Project, error) {
	if mode == "default" {
		mode = ""
	}
	if mode != "" && !validAuthMode(mode) {
		return nil, fmt.Errorf("auth mode %q: use %s, %s or default", mode, AuthBuiltin, AuthContainer)
	}
	if mode == AuthBuiltin && m.authRT == nil {
		return nil, errors.New("auth mode builtin is not available in this build")
	}
	m.mu.Lock()
	p, err := m.Get(ctx, ref)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	prev := ""
	if p.AuthModeSet {
		prev = p.AuthMode
	}
	if _, err := m.Meta.Exec(ctx, `update projects set auth_mode = nullif($2,'') where ref = $1`, ref, mode); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	p, err = m.Get(ctx, ref)
	if err == nil && p.Status == StatusRunning {
		err = m.ensureContainers(ctx, p)
		if err == nil {
			err = m.waitHealthy(ctx, p, 2*time.Minute)
		}
		if err != nil {
			bg := context.WithoutCancel(ctx)
			_, _ = m.Meta.Exec(bg, `update projects set auth_mode = nullif($2,'') where ref = $1`, ref, prev)
			if old, gerr := m.Get(bg, ref); gerr == nil {
				if rerr := m.ensureContainers(bg, old); rerr == nil {
					_ = m.waitHealthy(bg, old, 2*time.Minute)
				}
			}
			m.mu.Unlock()
			_ = m.runHooks(ctx, "start", snapshot(&startHooks), p, false)
			return nil, fmt.Errorf("%w (the previous mode was restored)", err)
		}
	}
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	_ = m.runHooks(ctx, "start", snapshot(&startHooks), p, false) // the gateway drops its cached copy
	return p, nil
}

// HandlerTransport is an http.RoundTripper that serves each request with an
// in-process handler and returns the buffered answer. The reverse proxy of the
// gateway uses it, so builtin auth gets the same header handling as a container.
// Responses are buffered: use it for small API answers only.
type HandlerTransport struct{ H http.Handler }

// RoundTrip implements http.RoundTripper.
func (t HandlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
	// The handler must not see the proxy's outbound-only state.
	r := req.Clone(req.Context())
	r.RequestURI = ""
	if r.Body == nil {
		r.Body = http.NoBody
	}
	t.H.ServeHTTP(rec, r)
	body := rec.body.Bytes()
	resp := &http.Response{
		Status:        fmt.Sprintf("%d %s", rec.status, http.StatusText(rec.status)),
		StatusCode:    rec.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        rec.snapshot,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
	if resp.Header == nil {
		resp.Header = rec.header.Clone()
	}
	return resp, nil
}

type bufferedResponse struct {
	header   http.Header
	snapshot http.Header
	status   int
	wrote    bool
	body     bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header { return b.header }

func (b *bufferedResponse) WriteHeader(code int) {
	if b.wrote {
		return
	}
	b.wrote = true
	b.status = code
	b.snapshot = b.header.Clone()
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	if !b.wrote {
		if b.header.Get("Content-Type") == "" {
			b.header.Set("Content-Type", http.DetectContentType(p))
		}
		b.WriteHeader(http.StatusOK)
	}
	return b.body.Write(p)
}

// Flush satisfies http.Flusher; the body is buffered anyway.
func (b *bufferedResponse) Flush() {}
