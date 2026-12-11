package functions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/functions/runner"
	"github.com/kilerstack/kilerstack/internal/project"
)

func route(pattern string, f func(*Service, http.ResponseWriter, *http.Request)) {
	admin.Register(pattern, func(a *app.App) http.Handler {
		s := shared(a.Manager)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f(s, w, r) })
	})
}

func init() {
	route("GET /api/admin/projects/{ref}/functions", (*Service).apiList)
	route("POST /api/admin/projects/{ref}/functions", (*Service).apiDeploy)
	route("PATCH /api/admin/projects/{ref}/functions/{slug}", (*Service).apiPatch)
	route("DELETE /api/admin/projects/{ref}/functions/{slug}", (*Service).apiDelete)
	route("GET /api/admin/projects/{ref}/functions/secrets", (*Service).apiGetSecrets)
	route("PUT /api/admin/projects/{ref}/functions/secrets", (*Service).apiPutSecrets)
	route("GET /api/admin/projects/{ref}/functions/logs", (*Service).apiLogs)
}

type view struct {
	Function
	URL string `json:"url"`
}

func (s *Service) views(ref string, fns []Function) []view {
	base := s.m.ProjectURL(ref) + prefix + "/"
	out := make([]view, 0, len(fns))
	for _, f := range fns {
		out = append(out, view{Function: f, URL: base + f.Slug})
	}
	return out
}

// project loads the project of the request or writes 404.
func (s *Service) project(w http.ResponseWriter, r *http.Request) *project.Project {
	p, err := s.m.Get(r.Context(), r.PathValue("ref"))
	if errors.Is(err, project.ErrNotFound) {
		admin.WriteError(w, http.StatusNotFound, "project not found")
		return nil
	}
	if err != nil {
		s.m.Log.Error("functions admin", "err", err)
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return nil
	}
	return p
}

// GET /api/admin/projects/{ref}/functions
func (s *Service) apiList(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	fns, err := s.list(r.Context(), p.Ref)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"functions": s.views(p.Ref, fns)})
}

// POST /api/admin/projects/{ref}/functions
//
// Body: tar.gz of a supabase/functions tree (<slug>/index.ts, _shared/, deno.json, import_map.json).
// Query:
//
//	only=a,b           deploy only these functions (shared files are always replaced)
//	no_verify_jwt=a,b  these functions get verify_jwt=false; every other deployed function gets true
//	prune=true         remove functions that are not in the archive
//
// The reply lists the deployed functions.
func (s *Service) apiDeploy(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	q := r.URL.Query()
	only := splitList(q.Get("only"))
	noJWT := splitList(q.Get("no_verify_jwt"))
	prune, _ := strconv.ParseBool(q.Get("prune"))

	s.deploy.Lock()
	defer s.deploy.Unlock()

	stage := filepath.Join(s.dir, ".staging")
	if err := os.MkdirAll(stage, 0o755); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	tmp, err := os.MkdirTemp(stage, p.Ref+"-")
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer os.RemoveAll(tmp)

	body, err := normalizeArchive(http.MaxBytesReader(w, r.Body, MaxArchiveBytes))
	if err == nil {
		err = Extract(body, tmp)
	}
	if err != nil {
		var ae *ArchiveError
		switch {
		case errors.As(err, &ae):
			admin.WriteError(w, http.StatusBadRequest, ae.Msg)
		case strings.Contains(err.Error(), "request body too large"):
			admin.WriteError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("archive is larger than %d MB", MaxArchiveBytes>>20))
		default:
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	lay, err := Scan(tmp)
	if err != nil {
		admin.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}

	selected := lay.Functions
	if len(only) > 0 {
		have := map[string]bool{}
		for _, f := range lay.Functions {
			have[f] = true
		}
		for _, o := range only {
			if !have[o] {
				admin.WriteError(w, http.StatusBadRequest, "function "+o+" is not in the archive")
				return
			}
		}
		selected = only
	}
	for _, n := range noJWT {
		if !contains(lay.Functions, n) {
			admin.WriteError(w, http.StatusBadRequest, "no_verify_jwt: function "+n+" is not in the archive")
			return
		}
	}

	owned, err := s.ownedSlugs(r.Context(), p.Ref)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, n := range selected {
		if o, ok := owned[n]; ok {
			admin.WriteError(w, http.StatusBadRequest, "function "+n+" belongs to plugin "+o+": manage it with kilerstack plugin")
			return
		}
	}
	if err := s.install(p.Ref, lay, selected, prune, owned); err != nil {
		s.m.Log.Error("functions: install", "ref", p.Ref, "err", err)
		admin.WriteError(w, http.StatusInternalServerError, "install failed: "+err.Error())
		return
	}
	if err := s.record(r.Context(), p.Ref, selected, noJWT, prune, lay.Functions); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.dropCache(p.Ref)

	// Warm up: start the runtime without making the caller wait.
	go func() {
		if err := s.EnsureRuntime(context.Background()); err != nil {
			s.m.Log.Warn("functions: start runtime", "err", err)
		}
	}()

	fns, err := s.list(r.Context(), p.Ref)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	deployed := map[string]bool{}
	for _, n := range selected {
		deployed[n] = true
	}
	var out []Function
	for _, f := range fns {
		if deployed[f.Slug] {
			out = append(out, f)
		}
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"deployed": s.views(p.Ref, out), "functions": s.views(p.Ref, fns)})
}

// install moves the new files from the staging tree into functions/<ref>/.
// Shared entries and the selected functions are replaced. With prune, function
// directories that are not in the archive are removed.
func (s *Service) install(ref string, lay *Layout, selected []string, prune bool, owned map[string]string) error {
	dst := s.projectDir(ref)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	replace := func(name string) error {
		target := filepath.Join(dst, name)
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		return os.Rename(filepath.Join(lay.Root, name), target)
	}
	for _, n := range lay.Shared {
		if err := replace(n); err != nil {
			return err
		}
	}
	for _, n := range selected {
		if err := replace(n); err != nil {
			return err
		}
	}
	if prune {
		ents, err := os.ReadDir(dst)
		if err != nil {
			return err
		}
		for _, e := range ents {
			n := e.Name()
			if e.IsDir() && !strings.HasPrefix(n, "_") && !strings.HasPrefix(n, ".") && hasEntrypoint(filepath.Join(dst, n)) &&
				!contains(lay.Functions, n) && owned[n] == "" {
				if err := os.RemoveAll(filepath.Join(dst, n)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// record writes the function rows. Deployed functions get verify_jwt=true
// unless named in noJWT. With prune, rows of functions that are gone are deleted.
func (s *Service) record(ctx context.Context, ref string, selected, noJWT []string, prune bool, inArchive []string) error {
	tx, err := s.m.Meta.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	for _, slug := range selected {
		if _, err := tx.Exec(ctx, `insert into functions(ref, slug, verify_jwt) values($1,$2,$3)
			on conflict (ref, slug) do update set verify_jwt = excluded.verify_jwt,
			  version = functions.version + 1, deployed_at = now()`, ref, slug, !contains(noJWT, slug)); err != nil {
			return err
		}
		// Default settings for a new function; a redeploy keeps the old ones.
		if _, err := tx.Exec(ctx, `insert into function_settings(ref, slug) values($1,$2) on conflict do nothing`, ref, slug); err != nil {
			return err
		}
	}
	if prune {
		// Plugin functions stay: the plugin owns them.
		if _, err := tx.Exec(ctx, `delete from functions f where f.ref=$1 and not (f.slug = any($2))
			and not exists (select from function_settings fs where fs.ref = f.ref and fs.slug = f.slug and fs.owner is not null)`,
			ref, inArchive); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// PATCH /api/admin/projects/{ref}/functions/{slug}
//
//	{"verify_jwt": false, "isolated": true, "net_allow": ["api.example.com"]}
//
// Every field is optional; at least one is needed. net_allow: a list of hosts
// (host or host:port; [] for no network) or null for any host. It needs the
// builtin runtime. There an isolated function always has a list: isolating a
// function without one gives it [].
func (s *Service) apiPatch(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	var b struct {
		VerifyJWT *bool           `json:"verify_jwt"`
		Isolated  *bool           `json:"isolated"`
		NetAllow  json.RawMessage `json:"net_allow"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	if b.VerifyJWT == nil && b.Isolated == nil && len(b.NetAllow) == 0 {
		admin.WriteError(w, http.StatusBadRequest, "nothing to change: send verify_jwt, isolated or net_allow")
		return
	}
	netSet := len(b.NetAllow) > 0
	netAllow, err := parseNetAllow(b.NetAllow)
	if err != nil {
		admin.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if netAllow != nil && !s.builtin {
		admin.WriteError(w, http.StatusBadRequest, "net_allow needs the builtin runtime (KILERSTACK_FUNCTIONS=builtin): "+
			"the container runtime cannot limit the network of one function")
		return
	}
	slug := r.PathValue("slug")
	ctx := r.Context()
	tx, err := s.m.Meta.Begin(ctx)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	cur := &Function{Ref: p.Ref}
	err = cur.scan(tx.QueryRow(ctx, `select `+fnCols+` from `+fnFrom+` where f.ref=$1 and f.slug=$2 for update of f`, p.Ref, slug))
	if errors.Is(err, pgx.ErrNoRows) {
		admin.WriteError(w, http.StatusNotFound, "function not found")
		return
	}
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cur.Owner != "" {
		admin.WriteError(w, http.StatusBadRequest, "function "+slug+" belongs to plugin "+cur.Owner+": its settings come from the plugin manifest")
		return
	}
	if b.VerifyJWT != nil {
		if _, err := tx.Exec(ctx, `update functions set verify_jwt=$3 where ref=$1 and slug=$2`, p.Ref, slug, *b.VerifyJWT); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	isolated, net := cur.Isolated, cur.NetAllow
	if b.Isolated != nil {
		isolated = *b.Isolated
	}
	if netSet {
		net = netAllow
	}
	if s.builtin && isolated && net == nil {
		if netSet {
			admin.WriteError(w, http.StatusBadRequest, "an isolated function needs a network list: send [] for no network")
			return
		}
		net = []string{} // isolating a function without a list: no network
	}
	if b.Isolated != nil || netSet || !sameList(net, cur.NetAllow) {
		if _, err := tx.Exec(ctx, `insert into function_settings(ref, slug, isolated, net_allow) values($1,$2,$3,$4)
			on conflict (ref, slug) do update set isolated = excluded.isolated, net_allow = excluded.net_allow`,
			p.Ref, slug, isolated, net); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.dropCache(p.Ref)
	f, err := s.lookup(ctx, p.Ref, slug)
	if err != nil || f == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	admin.WriteJSON(w, http.StatusOK, s.views(p.Ref, []Function{*f})[0])
}

// DELETE /api/admin/projects/{ref}/functions/{slug}
func (s *Service) apiDelete(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	slug := r.PathValue("slug")
	if !slugRe.MatchString(slug) {
		admin.WriteError(w, http.StatusNotFound, "function not found")
		return
	}
	s.deploy.Lock()
	defer s.deploy.Unlock()
	if owner, _, err := OwnerOf(r.Context(), s.m, p.Ref, slug); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	} else if owner != "" {
		admin.WriteError(w, http.StatusBadRequest, "function "+slug+" belongs to plugin "+owner+": uninstall or update the plugin instead")
		return
	}
	tag, err := s.m.Meta.Exec(r.Context(), `delete from functions where ref=$1 and slug=$2`, p.Ref, slug)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		admin.WriteError(w, http.StatusNotFound, "function not found")
		return
	}
	if err := os.RemoveAll(filepath.Join(s.projectDir(p.Ref), slug)); err != nil {
		s.m.Log.Warn("functions: remove files", "ref", p.Ref, "slug", slug, "err", err)
	}
	s.dropCache(p.Ref)
	s.metrics.forget(p.Ref, slug)
	w.WriteHeader(http.StatusNoContent)
}

// GET /api/admin/projects/{ref}/functions/secrets: names only, never values.
func (s *Service) apiGetSecrets(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	secrets, err := s.loadSecrets(r.Context(), p.Ref)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	names := make([]string, 0, len(secrets))
	scoped := map[string][]string{}
	for _, sc := range secrets {
		names = append(names, sc.name)
		if sc.functions != nil {
			scoped[sc.name] = sc.functions
		}
	}
	sort.Strings(names)
	admin.WriteJSON(w, http.StatusOK, map[string]any{
		"secrets":  names,
		"scoped":   scoped, // name -> the functions that see it; other secrets reach every non-isolated function
		"reserved": []string{"SUPABASE_URL", "SUPABASE_ANON_KEY", "SUPABASE_SERVICE_ROLE_KEY", "SUPABASE_DB_URL"},
	})
}

// PUT /api/admin/projects/{ref}/functions/secrets
//
//	{"set": {"NAME": "value"}, "delete": ["NAME"], "functions": ["a", "b"]}
//
// "functions" applies to the names in "set": a list limits them to those
// functions, null makes them visible to every function that is not isolated.
// Without the field a new secret has no list and an existing one keeps its list.
func (s *Service) apiPutSecrets(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	var b struct {
		Set       map[string]string `json:"set"`
		Delete    []string          `json:"delete"`
		Functions json.RawMessage   `json:"functions"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	targets, err := parseTargets(b.Functions)
	if err != nil {
		admin.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if targets != nil && len(b.Set) == 0 {
		admin.WriteError(w, http.StatusBadRequest, "functions applies to the secrets in set; set is empty")
		return
	}
	kv := map[string]string{}
	for k, v := range b.Set {
		if v == "" {
			admin.WriteError(w, http.StatusBadRequest, "empty value for "+k+"; use delete")
			return
		}
		kv[k] = v
	}
	for _, k := range b.Delete {
		kv[k] = ""
	}
	for k := range kv {
		if reservedSecret(k) {
			admin.WriteError(w, http.StatusBadRequest, k+": names that start with SUPABASE_ are reserved")
			return
		}
		if pluginSecret(k) {
			admin.WriteError(w, http.StatusBadRequest, k+": names that start with PLUGIN_ belong to plugins: use kilerstack plugin secret")
			return
		}
	}
	// The secrets travel in one request header: keep them small.
	cur, err := s.m.ProjectEnv(r.Context(), p.Ref, project.ScopeFunctions)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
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
	if size > MaxSecretsBytes {
		admin.WriteError(w, http.StatusBadRequest, fmt.Sprintf("secrets are larger than %d KB in total", MaxSecretsBytes>>10))
		return
	}
	if err := s.m.SetEnvsFor(context.WithoutCancel(r.Context()), p.Ref, project.ScopeFunctions, kv, targets); err != nil {
		admin.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.dropCache(p.Ref)
	s.touchSecretTimes(r.Context(), p.Ref, b.Set, b.Delete)
	w.WriteHeader(http.StatusNoContent)
}

// GET /api/admin/projects/{ref}/functions/logs?tail=200
// The runtime is shared, so the lines of all projects are mixed.
func (s *Service) apiLogs(w http.ResponseWriter, r *http.Request) {
	if s.project(w, r) == nil {
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if tail <= 0 {
		tail = 200
	}
	if tail > 2000 {
		tail = 2000
	}
	out, err := s.Logs(r.Context(), tail)
	if err != nil {
		admin.WriteJSON(w, http.StatusOK, map[string]any{"service": "functions", "shared": true, "logs": ""})
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"service": "functions", "shared": true, "logs": out})
}

// parseNetAllow reads the net_allow field of a PATCH: absent or null (nil
// result) or a list of hosts ([]: no network). Hosts are checked and made
// lower case; duplicates go.
func parseNetAllow(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, errors.New("net_allow must be a list of hosts or null")
	}
	if list == nil {
		return nil, nil
	}
	if len(list) > runner.MaxNetHosts {
		return nil, fmt.Errorf("net_allow: at most %d hosts", runner.MaxNetHosts)
	}
	out := []string{}
	for _, h := range list {
		n, err := runner.NormalizeHost(h)
		if err != nil {
			return nil, fmt.Errorf("net_allow: %q: %v (use host or host:port)", h, err)
		}
		if !contains(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

func sameList(a, b []string) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// parseTargets reads the "functions" field of a secrets request: absent (nil
// result), null (every non-isolated function) or a list of function slugs.
func parseTargets(raw json.RawMessage) (*project.EnvTargets, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, errors.New("functions must be a list of function names or null")
	}
	if list == nil {
		return &project.EnvTargets{}, nil
	}
	if len(list) == 0 {
		return nil, errors.New("functions: name at least one function, or send null for every function")
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for _, f := range list {
		if !slugRe.MatchString(f) {
			return nil, fmt.Errorf("functions: %q is not a function name", f)
		}
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return &project.EnvTargets{Functions: out}, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
