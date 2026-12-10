package admin

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Version is reported by GET /api/admin/info.
const Version = "dev"

// createJob tracks one project creation. Creating takes seconds (template
// copy, two containers), so the API starts it in the background.
type createJob struct {
	done     chan struct{}
	err      error
	finished time.Time
}

type projectsAPI struct {
	a    *app.App
	mu   sync.Mutex
	jobs map[string]*createJob
}

var (
	projectsOnce   sync.Once
	projectsShared *projectsAPI
)

func sharedProjects(a *app.App) *projectsAPI {
	projectsOnce.Do(func() { projectsShared = &projectsAPI{a: a, jobs: map[string]*createJob{}} })
	return projectsShared
}

func route(pattern string, f func(*projectsAPI, http.ResponseWriter, *http.Request)) {
	Register(pattern, func(a *app.App) http.Handler {
		pa := sharedProjects(a)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f(pa, w, r) })
	})
}

func init() {
	route("GET /api/admin/info", (*projectsAPI).info)
	route("GET /api/admin/session", (*projectsAPI).session)
	route("POST /api/admin/logout", (*projectsAPI).logout)
	route("GET /api/admin/projects", (*projectsAPI).list)
	route("POST /api/admin/projects", (*projectsAPI).create)
	route("GET /api/admin/projects/{ref}", (*projectsAPI).get)
	route("DELETE /api/admin/projects/{ref}", (*projectsAPI).remove)
	route("GET /api/admin/projects/{ref}/keys", (*projectsAPI).keys)
	route("POST /api/admin/projects/{ref}/rotate-keys", (*projectsAPI).rotateKeys)
	route("POST /api/admin/projects/{ref}/start", (*projectsAPI).start)
	route("POST /api/admin/projects/{ref}/stop", (*projectsAPI).stop)
	route("GET /api/admin/projects/{ref}/env/{scope}", (*projectsAPI).getEnv)
	route("PUT /api/admin/projects/{ref}/env/{scope}", (*projectsAPI).putEnv)
	route("GET /api/admin/projects/{ref}/logs", (*projectsAPI).logs)
}

// ---- views ----

type projectView struct {
	Ref        string            `json:"ref"`
	Name       string            `json:"name"`
	Status     string            `json:"status"`
	URL        string            `json:"url"`
	DBName     string            `json:"db_name,omitempty"`
	AnonKey    string            `json:"anon_key,omitempty"`
	CreatedAt  *time.Time        `json:"created_at,omitempty"`
	Error      string            `json:"error,omitempty"`
	Containers map[string]string `json:"containers,omitempty"`
	AuthMode   string            `json:"auth_mode,omitempty"`
}

func (pa *projectsAPI) view(p *project.Project) projectView {
	t := p.CreatedAt
	return projectView{Ref: p.Ref, Name: p.Name, Status: p.Status, URL: pa.a.Manager.ProjectURL(p.Ref),
		DBName: p.DBName, AnonKey: p.AnonKey, CreatedAt: &t, AuthMode: p.AuthMode}
}

func (pa *projectsAPI) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, project.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "project not found")
		return
	}
	pa.a.Log.Error("admin api", "err", err)
	WriteError(w, http.StatusInternalServerError, err.Error())
}

// ---- handlers ----

func (pa *projectsAPI) info(w http.ResponseWriter, r *http.Request) {
	c := pa.a.Cfg
	mode := "path"
	if c.BaseDomain != "" {
		mode = "host"
	}
	WriteJSON(w, http.StatusOK, map[string]any{
		"version": Version, "instance": c.Instance, "url_mode": mode, "base_domain": c.BaseDomain,
		"public_url": c.PublicURL, "principal": PrincipalFrom(r.Context()),
	})
}

func (pa *projectsAPI) session(w http.ResponseWriter, r *http.Request) {
	pr := PrincipalFrom(r.Context())
	WriteJSON(w, http.StatusOK, map[string]any{"authenticated": true, "kind": pr.Kind, "csrf_token": pr.CSRF})
}

func (pa *projectsAPI) logout(w http.ResponseWriter, r *http.Request) {
	if au := SharedAuth(); au != nil {
		au.EndSession(w, r)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (pa *projectsAPI) list(w http.ResponseWriter, r *http.Request) {
	ps, err := pa.a.Manager.List(r.Context())
	if err != nil {
		pa.fail(w, err)
		return
	}
	pr := PrincipalFrom(r.Context())
	out := make([]projectView, 0, len(ps))
	seen := map[string]bool{}
	for _, p := range ps {
		if !pr.CanSeeProject(p.Ref) {
			continue // a token limited to some projects sees only those
		}
		v := pa.view(p)
		v.AnonKey = ""
		pa.applyJob(&v)
		seen[p.Ref] = true
		out = append(out, v)
	}
	// A job whose row does not exist yet or failed and left no row.
	pa.mu.Lock()
	for ref, j := range pa.jobs {
		if seen[ref] || !pr.CanSeeProject(ref) {
			continue
		}
		v := projectView{Ref: ref, Status: "creating", URL: pa.a.Manager.ProjectURL(ref)}
		if isDone(j) {
			v.Status = "error"
			if j.err != nil {
				v.Error = j.err.Error()
			}
		}
		out = append(out, v)
	}
	pa.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	WriteJSON(w, http.StatusOK, map[string]any{"projects": out})
}

func isDone(j *createJob) bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// applyJob adds the error of a failed background create, if any.
func (pa *projectsAPI) applyJob(v *projectView) {
	pa.mu.Lock()
	defer pa.mu.Unlock()
	if j := pa.jobs[v.Ref]; j != nil && isDone(j) {
		if j.err != nil {
			v.Status, v.Error = "error", j.err.Error()
		} else if time.Since(j.finished) > time.Hour {
			delete(pa.jobs, v.Ref)
		}
	}
}

type createBody struct {
	Name         string `json:"name"`
	Ref          string `json:"ref"`
	JWTSecret    string `json:"jwt_secret"`
	ConfirmEmail bool   `json:"confirm_email"`
	SiteURL      string `json:"site_url"`
	RedirectURLs string `json:"redirect_urls"`
	AuthMode     string `json:"auth_mode"` // builtin, container or empty (follow KILERSTACK_AUTH)
}

// create starts a project in the background. With ?wait=true it answers when
// the project is running (or failed). Without it, it answers 202 at once;
// poll GET /api/admin/projects/{ref}.
func (pa *projectsAPI) create(w http.ResponseWriter, r *http.Request) {
	var b createBody
	if !ReadJSON(w, r, &b) {
		return
	}
	if b.Name == "" || len(b.Name) > 64 {
		WriteError(w, http.StatusBadRequest, "name is required (max 64 chars)")
		return
	}
	if b.Ref == "" {
		b.Ref = project.NewRef()
	} else if !project.ValidRef(b.Ref) {
		WriteError(w, http.StatusBadRequest, "ref: use 4-30 chars, a-z and 0-9, start with a letter")
		return
	}
	if b.JWTSecret != "" && len(b.JWTSecret) < 32 {
		WriteError(w, http.StatusBadRequest, "jwt_secret must have at least 32 chars")
		return
	}
	if b.AuthMode != "" && b.AuthMode != project.AuthBuiltin && b.AuthMode != project.AuthContainer {
		WriteError(w, http.StatusBadRequest, "auth_mode must be builtin or container")
		return
	}
	if _, err := pa.a.Manager.Get(r.Context(), b.Ref); err == nil {
		WriteError(w, http.StatusConflict, "ref already exists")
		return
	}

	pa.mu.Lock()
	if j := pa.jobs[b.Ref]; j != nil && !isDone(j) {
		pa.mu.Unlock()
		WriteError(w, http.StatusConflict, "ref is being created")
		return
	}
	j := &createJob{done: make(chan struct{})}
	pa.jobs[b.Ref] = j
	pa.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		_, err := pa.a.Manager.Create(ctx, project.CreateOptions{
			Name: b.Name, Ref: b.Ref, JWTSecret: b.JWTSecret, ConfirmEmail: b.ConfirmEmail,
			SiteURL: b.SiteURL, RedirectURLs: b.RedirectURLs, AuthMode: b.AuthMode})
		pa.mu.Lock()
		j.err, j.finished = err, time.Now()
		pa.mu.Unlock()
		close(j.done)
	}()

	if wait, _ := strconv.ParseBool(r.URL.Query().Get("wait")); wait {
		select {
		case <-j.done:
		case <-r.Context().Done():
			return
		}
		if j.err != nil {
			WriteError(w, http.StatusInternalServerError, j.err.Error())
			return
		}
		p, err := pa.a.Manager.Get(r.Context(), b.Ref)
		if err != nil {
			pa.fail(w, err)
			return
		}
		WriteJSON(w, http.StatusCreated, pa.view(p))
		return
	}
	WriteJSON(w, http.StatusAccepted, projectView{Ref: b.Ref, Name: b.Name, Status: "creating",
		URL: pa.a.Manager.ProjectURL(b.Ref)})
}

func (pa *projectsAPI) get(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	p, err := pa.a.Manager.Get(r.Context(), ref)
	if errors.Is(err, project.ErrNotFound) {
		pa.mu.Lock()
		j := pa.jobs[ref]
		pa.mu.Unlock()
		if j != nil {
			v := projectView{Ref: ref, Status: "creating", URL: pa.a.Manager.ProjectURL(ref)}
			if isDone(j) {
				v.Status = "error"
				if j.err != nil {
					v.Error = j.err.Error()
				}
			}
			WriteJSON(w, http.StatusOK, v)
			return
		}
	}
	if err != nil {
		pa.fail(w, err)
		return
	}
	v := pa.view(p)
	pa.applyJob(&v)
	v.Containers = map[string]string{}
	for _, svc := range []string{"auth", "rest"} {
		st := "missing"
		if svc == "auth" && p.AuthMode == project.AuthBuiltin {
			st = pa.a.Manager.AuthState(p) // GoTrue runs in this process
		} else if info, err := pa.a.Manager.Docker.Inspect(r.Context(), pa.a.Cfg.Name(ref, svc)); err != nil {
			st = "unknown"
		} else if info != nil {
			st = info.Status
		}
		v.Containers[svc] = st
	}
	WriteJSON(w, http.StatusOK, v)
}

// remove deletes a project. The caller must repeat the name or the ref in
// ?confirm=, so a stray DELETE cannot drop a database.
func (pa *projectsAPI) remove(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	p, err := pa.a.Manager.Get(r.Context(), ref)
	if errors.Is(err, project.ErrNotFound) {
		// A failed background create leaves no row, only the job. Deleting
		// it dismisses the "error" entry of the list.
		pa.mu.Lock()
		j := pa.jobs[ref]
		if j != nil && isDone(j) {
			delete(pa.jobs, ref)
			pa.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		pa.mu.Unlock()
	}
	if err != nil {
		pa.fail(w, err)
		return
	}
	if c := r.URL.Query().Get("confirm"); c != p.Name && c != p.Ref {
		WriteError(w, http.StatusBadRequest, "add ?confirm=<project name or ref>; delete removes the database and all data")
		return
	}
	if err := pa.a.Manager.Delete(context.WithoutCancel(r.Context()), ref); err != nil {
		pa.fail(w, err)
		return
	}
	pa.mu.Lock()
	delete(pa.jobs, ref)
	pa.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (pa *projectsAPI) keys(w http.ResponseWriter, r *http.Request) {
	p, err := pa.a.Manager.Get(r.Context(), r.PathValue("ref"))
	if err != nil {
		pa.fail(w, err)
		return
	}
	out := map[string]any{"ref": p.Ref, "url": pa.a.Manager.ProjectURL(p.Ref),
		"anon_key": p.AnonKey, "service_role_key": p.ServiceKey}
	if s, _ := strconv.ParseBool(r.URL.Query().Get("secret")); s {
		out["jwt_secret"] = p.JWTSecret
	}
	WriteJSON(w, http.StatusOK, out)
}

// rotateKeys makes a new JWT secret and new keys. All user sessions end.
// The reply holds the new keys: {"anon_key", "service_role_key"}.
func (pa *projectsAPI) rotateKeys(w http.ResponseWriter, r *http.Request) {
	p, err := pa.a.Manager.RotateKeys(context.WithoutCancel(r.Context()), r.PathValue("ref"))
	if err != nil {
		pa.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"ref": p.Ref, "anon_key": p.AnonKey, "service_role_key": p.ServiceKey})
}

func (pa *projectsAPI) start(w http.ResponseWriter, r *http.Request) {
	if err := pa.a.Manager.Start(context.WithoutCancel(r.Context()), r.PathValue("ref")); err != nil {
		pa.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (pa *projectsAPI) stop(w http.ResponseWriter, r *http.Request) {
	if err := pa.a.Manager.Stop(context.WithoutCancel(r.Context()), r.PathValue("ref")); err != nil {
		pa.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var secretKeyRe = regexp.MustCompile(`(?i)(PASS|SECRET|TOKEN|KEY)`)

// A key that names a flag, a length or a time is not a secret even when it
// holds one of the words above (GOTRUE_PASSWORD_MIN_LENGTH, ..._TOKEN_REFRESH).
var plainKeyRe = regexp.MustCompile(`(?i)_(ENABLED|LENGTH|CHARACTERS|INTERVAL|REFRESH|REAUTHENTICATION|PROVIDER|URI)$`)

func isSecretKey(k string) bool { return secretKeyRe.MatchString(k) && !plainKeyRe.MatchString(k) }

type envItem struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
}

// getEnv lists the settings of a scope. Secret values are never returned:
// value is "" and secret is true.
func (pa *projectsAPI) getEnv(w http.ResponseWriter, r *http.Request) {
	env, err := pa.a.Manager.ProjectEnv(r.Context(), r.PathValue("ref"), r.PathValue("scope"))
	if err != nil {
		pa.fail(w, err)
		return
	}
	items := make([]envItem, 0, len(env))
	// Function secrets have free names (DATABASE_URL, STRIPE_WEBHOOK, ...): a name check cannot
	// tell a secret from a flag, so every value of this scope is a secret.
	allSecret := r.PathValue("scope") == project.ScopeFunctions
	for k, v := range env {
		it := envItem{Key: k, Value: v}
		if allSecret || isSecretKey(k) {
			it.Value, it.Secret = "", true
		}
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Key < items[j].Key })
	WriteJSON(w, http.StatusOK, map[string]any{"env": items})
}

// putEnv sets and deletes settings in one step. The container restarts once.
// Body: {"set": {"KEY": "value"}, "delete": ["KEY"]}.
func (pa *projectsAPI) putEnv(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Set    map[string]string `json:"set"`
		Delete []string          `json:"delete"`
	}
	if !ReadJSON(w, r, &b) {
		return
	}
	kv := map[string]string{}
	for k, v := range b.Set {
		if v == "" {
			WriteError(w, http.StatusBadRequest, "empty value for "+k+"; use delete")
			return
		}
		kv[k] = v
	}
	for _, k := range b.Delete {
		kv[k] = ""
	}
	ref := r.PathValue("ref")
	if err := pa.a.Manager.SetEnvs(context.WithoutCancel(r.Context()), ref, r.PathValue("scope"), kv); err != nil {
		if errors.Is(err, project.ErrNotFound) {
			pa.fail(w, err)
			return
		}
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// logs returns the last lines of a project container.
// Query: service=auth|rest (default auth), tail=1..2000 (default 200).
func (pa *projectsAPI) logs(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	if _, err := pa.a.Manager.Get(r.Context(), ref); err != nil {
		pa.fail(w, err)
		return
	}
	svc := r.URL.Query().Get("service")
	if svc == "" {
		svc = "auth"
	}
	if svc != "auth" && svc != "rest" {
		WriteError(w, http.StatusBadRequest, "service must be auth or rest")
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if tail <= 0 {
		tail = 200
	}
	if tail > 2000 {
		tail = 2000
	}
	if p, _ := pa.a.Manager.Get(r.Context(), ref); svc == "auth" && p != nil && p.AuthMode == project.AuthBuiltin && pa.a.Manager.AuthRuntime() != nil {
		WriteJSON(w, http.StatusOK, map[string]any{"service": svc, "logs": pa.a.Manager.AuthRuntime().Logs(ref, tail)})
		return
	}
	out, err := pa.a.Manager.Docker.Logs(r.Context(), pa.a.Cfg.Name(ref, svc), tail)
	if err != nil {
		pa.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"service": svc, "logs": out})
}
