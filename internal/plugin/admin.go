package plugin

// Admin API: /api/admin/projects/{ref}/plugins (docs/ops.md, "Plugins").
// Managing plugins is a write; a read-only token can list them, read the
// detail (no secret values are ever returned) and run the health check.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/functions"
	"github.com/kilerstack/kilerstack/internal/project"
)

func route(pattern string, f func(*Service, http.ResponseWriter, *http.Request)) {
	admin.Register(pattern, func(a *app.App) http.Handler {
		s := forApp(a)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f(s, w, r) })
	})
}

func init() {
	const base = "/api/admin/projects/{ref}/plugins"
	route("GET "+base, (*Service).apiList)
	route("POST "+base, (*Service).apiInstall)
	route("GET "+base+"/{id}", (*Service).apiDetail)
	route("PUT "+base+"/{id}/settings", (*Service).apiSettings)
	route("PUT "+base+"/{id}/secrets", (*Service).apiSecrets)
	route("POST "+base+"/{id}/update", (*Service).apiUpdate)
	route("POST "+base+"/{id}/disable", (*Service).apiDisable)
	route("POST "+base+"/{id}/enable", (*Service).apiEnable)
	route("DELETE "+base+"/{id}", (*Service).apiUninstall)
	route("POST "+base+"/{id}/health", (*Service).apiHealth)
	route("GET /api/admin/plugins/catalog", (*Service).apiCatalog)
	route("POST "+base+"/install-from-catalog", (*Service).apiInstallFromCatalog)
	route("POST "+base+"/{id}/update-from-catalog", (*Service).apiUpdateFromCatalog)
	route("POST "+base+"/{id}/pages/{page}", (*Service).apiPage)
}

// writeErr maps an error to its HTTP answer.
func (s *Service) writeErr(w http.ResponseWriter, err error) {
	var ue *userError
	var pe *PackageError
	var ps Problems
	switch {
	case errors.As(err, &ue):
		body := map[string]any{"message": ue.msg}
		for k, v := range ue.extra {
			body[k] = v
		}
		admin.WriteJSON(w, ue.status, body)
	case errors.As(err, &ps):
		admin.WriteJSON(w, http.StatusBadRequest, map[string]any{"message": "the package has problems:\n" + ps.Error(), "problems": ps})
	case errors.As(err, &pe):
		admin.WriteError(w, http.StatusBadRequest, pe.Msg)
	default:
		s.m.Log.Error("plugin admin", "err", err)
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
	}
}

func (s *Service) project(w http.ResponseWriter, r *http.Request) *project.Project {
	p, err := s.m.Get(r.Context(), r.PathValue("ref"))
	if errors.Is(err, project.ErrNotFound) {
		admin.WriteError(w, http.StatusNotFound, "project not found")
		return nil
	}
	if err != nil {
		s.writeErr(w, err)
		return nil
	}
	return p
}

func pluginID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !ValidID(id) {
		admin.WriteError(w, http.StatusNotFound, "plugin not found")
		return "", false
	}
	return id, true
}

func flag(r *http.Request, name string) bool {
	v, _ := strconv.ParseBool(r.URL.Query().Get(name))
	if !v && r.MultipartForm != nil {
		v, _ = strconv.ParseBool(r.FormValue(name))
	}
	return v
}

// readPackage reads the request body (tar.gz, or multipart with a "package"
// file) into a staging directory and loads it. The caller runs cleanup.
func (s *Service) readPackage(w http.ResponseWriter, r *http.Request) (*Package, func(), error) {
	var body io.Reader = http.MaxBytesReader(w, r.Body, MaxPackageBytes+1<<20)
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		r.Body = http.MaxBytesReader(w, r.Body, MaxPackageBytes+1<<20)
		if err := r.ParseMultipartForm(MaxPackageBytes + 1<<20); err != nil {
			return nil, nil, pkgErr("bad multipart body: %v", err)
		}
		f, _, err := r.FormFile("package")
		if err != nil {
			return nil, nil, pkgErr(`multipart body needs a file field "package" (the .tar.gz)`)
		}
		defer f.Close()
		body = f
	}
	return s.stagePackage(body)
}

// stagePackage unpacks a .tar.gz into a staging directory and loads it. File
// and catalog installs both come through here.
func (s *Service) stagePackage(body io.Reader) (*Package, func(), error) {
	stage := filepath.Join(s.dir, ".staging")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return nil, nil, err
	}
	tmp, err := os.MkdirTemp(stage, "pkg-")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { os.RemoveAll(tmp) }
	root, err := ExtractTarGz(body, tmp)
	if err != nil {
		cleanup()
		if strings.Contains(err.Error(), "request body too large") {
			return nil, nil, pkgErr("the package is larger than %d MB", MaxPackageBytes>>20)
		}
		return nil, nil, err
	}
	pkg, ps := Load(root)
	if ps != nil {
		cleanup()
		return nil, nil, ps
	}
	return pkg, cleanup, nil
}

// listItem is one plugin in the list.
type listItem struct {
	*Record
	Name           string    `json:"name"`
	Summary        string    `json:"summary"`
	Functions      []string  `json:"functions"`
	MissingSecrets []string  `json:"missing_secrets"`
	Pages          []PageRef `json:"pages"`
}

// PageRef names a UI page of a plugin (the panel lists them in its sidebar).
type PageRef struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Function string `json:"function,omitempty"`
}

func pageRefs(m *Manifest) []PageRef {
	out := []PageRef{}
	if m.UI != nil {
		for _, p := range m.UI.Pages {
			out = append(out, PageRef{ID: p.ID, Title: p.Title, Function: p.Function})
		}
	}
	return out
}

// GET /api/admin/projects/{ref}/plugins
func (s *Service) apiList(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	recs, err := s.records(r.Context(), p.Ref)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	out := []listItem{}
	for _, rec := range recs {
		missing, err := s.missingSecrets(r.Context(), p.Ref, rec.Manifest)
		if err != nil {
			s.writeErr(w, err)
			return
		}
		item := listItem{Record: rec, Name: rec.Manifest.Name, Summary: rec.Manifest.Summary, MissingSecrets: missing,
			Functions: functionNames(rec.Manifest), Pages: pageRefs(rec.Manifest)}
		if rec.Orphaned {
			item.Functions, item.MissingSecrets, item.Pages = []string{}, []string{}, []PageRef{}
		}
		out = append(out, item)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"plugins": out})
}

// POST /api/admin/projects/{ref}/plugins[?dry_run=true]  body: the package (.tar.gz or multipart "package")
func (s *Service) apiInstall(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	pkg, cleanup, err := s.readPackage(w, r)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	defer cleanup()
	res, err := s.Install(context.WithoutCancel(r.Context()), p, pkg, flag(r, "dry_run"))
	if err != nil {
		s.writeErr(w, err)
		return
	}
	status := http.StatusCreated
	if res.DryRun {
		status = http.StatusOK
	}
	admin.WriteJSON(w, status, res)
}

// POST /api/admin/projects/{ref}/plugins/{id}/update[?approve_permissions=true&dry_run=true]
func (s *Service) apiUpdate(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	pkg, cleanup, err := s.readPackage(w, r)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	defer cleanup()
	res, err := s.Update(context.WithoutCancel(r.Context()), p, id, pkg, flag(r, "approve_permissions"), flag(r, "dry_run"))
	if err != nil {
		s.writeErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, res)
}

type settingView struct {
	Field
	Value     any  `json:"value"`
	IsDefault bool `json:"is_default"`
}

type secretView struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Type     string `json:"type"`
	Help     string `json:"help,omitempty"`
	Required bool   `json:"required"`
	Env      string `json:"env"`
	IsSet    bool   `json:"is_set"`
}

type functionView struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	VerifyJWT bool   `json:"verify_jwt"`
	UI        bool   `json:"ui,omitempty"`
}

// GET /api/admin/projects/{ref}/plugins/{id}
func (s *Service) apiDetail(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	rec, err := s.get(ctx, p.Ref, id)
	if err == nil && rec == nil {
		err = refuse(404, "plugin %s is not installed in project %s", id, p.Ref)
	}
	if err != nil {
		s.writeErr(w, err)
		return
	}
	m := rec.Manifest
	stored, err := s.storedSettings(ctx, p.Ref, id)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	set, err := s.secretsSet(ctx, p.Ref, m)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	migs, err := s.migrations(ctx, p.Ref, id)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	eff := EffectiveSettings(m, stored)
	settings := []settingView{}
	for _, f := range m.Settings {
		_, custom := stored[f.Key]
		settings = append(settings, settingView{Field: f, Value: eff[f.Key], IsDefault: !custom})
	}
	secrets, missing := []secretView{}, []string{}
	for _, f := range m.Secrets {
		secrets = append(secrets, secretView{Key: f.Key, Label: f.Label, Type: f.Type, Help: f.Help, Required: f.Required,
			Env: SecretEnv(id, f.Key), IsSet: set[f.Key]})
		if f.Required && !set[f.Key] {
			missing = append(missing, f.Key)
		}
	}
	fns := []functionView{}
	for _, f := range m.Functions {
		if rec.Orphaned {
			break
		}
		name := FunctionName(id, f.Slug)
		fns = append(fns, functionView{Name: name, URL: s.m.ProjectURL(p.Ref) + "/functions/v1/" + name, VerifyJWT: f.JWT(), UI: f.UI})
	}
	perms := []string{}
	for _, pm := range m.perms {
		perms = append(perms, pm.String())
	}
	grants := []Grant{}
	if !rec.Orphaned {
		if grants, err = s.grantsOf(ctx, p, id); err != nil {
			s.writeErr(w, err)
			return
		}
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{
		"plugin": rec, "name": m.Name, "summary": m.Summary, "manifest": m, "permissions": perms,
		"schema": SchemaName(id), "login": LoginName(p.DBName, id), "grants": grants,
		"functions": fns, "settings": settings, "secrets": secrets, "missing_secrets": missing, "migrations": migs,
	})
}

// PUT /api/admin/projects/{ref}/plugins/{id}/settings  {"key": value, "other": null}
func (s *Service) apiSettings(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	var body map[string]any
	if !admin.ReadJSON(w, r, &body) {
		return
	}
	if len(body) == 0 {
		admin.WriteError(w, http.StatusBadRequest, "send {\"key\": value}; null resets a key to its default")
		return
	}
	eff, err := s.SetSettings(context.WithoutCancel(r.Context()), p, id, body)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"settings": eff})
}

// PUT /api/admin/projects/{ref}/plugins/{id}/secrets  {"set": {"KEY": "value"}, "delete": ["KEY"]}
// Values are write-only: no route returns them.
func (s *Service) apiSecrets(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	var body struct {
		Set    map[string]string `json:"set"`
		Delete []string          `json:"delete"`
	}
	if !admin.ReadJSON(w, r, &body) {
		return
	}
	st, err := s.SetSecrets(context.WithoutCancel(r.Context()), p, id, body.Set, body.Delete)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"status": st})
}

func (s *Service) apiDisable(w http.ResponseWriter, r *http.Request) { s.apiSetEnabled(w, r, false) }
func (s *Service) apiEnable(w http.ResponseWriter, r *http.Request)  { s.apiSetEnabled(w, r, true) }

func (s *Service) apiSetEnabled(w http.ResponseWriter, r *http.Request, on bool) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	st, err := s.SetEnabled(context.WithoutCancel(r.Context()), p, id, on)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"id": id, "status": st})
}

// DELETE /api/admin/projects/{ref}/plugins/{id}[?keep_data=true]
func (s *Service) apiUninstall(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	res, err := s.Uninstall(context.WithoutCancel(r.Context()), p, id, flag(r, "keep_data"))
	if err != nil {
		s.writeErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, res)
}

// POST /api/admin/projects/{ref}/plugins/{id}/health
func (s *Service) apiHealth(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	healthy, msg, err := s.Health(r.Context(), p, id)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"id": id, "healthy": healthy, "error": msg})
}

// GET /api/admin/plugins/catalog[?ref=<ref>]
// One entry per plugin (the latest version). With ref: the installed
// version, status and update_available of that project.
func (s *Service) apiCatalog(w http.ResponseWriter, r *http.Request) {
	all, sources := sharedCatalog().list(r.Context())
	entries := latest(all)
	if ref := r.URL.Query().Get("ref"); ref != "" {
		p, err := s.m.Get(r.Context(), ref)
		if errors.Is(err, project.ErrNotFound) {
			admin.WriteError(w, http.StatusNotFound, "project not found")
			return
		}
		if err != nil {
			s.writeErr(w, err)
			return
		}
		recs, err := s.records(r.Context(), p.Ref)
		if err != nil {
			s.writeErr(w, err)
			return
		}
		for i := range entries {
			e := &entries[i]
			for _, rec := range recs {
				if rec.ID != e.ID {
					continue
				}
				e.Status = rec.Status
				if !rec.Orphaned {
					e.Installed = rec.Version
					e.UpdateAvailable = newer(e.Version, rec.Version)
				}
			}
		}
	}
	if entries == nil {
		entries = []CatalogEntry{}
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"plugins": entries, "sources": sources,
		"functions_builtin": functions.Builtin(s.m)})
}

type catalogBody struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

// catalogPackage reads {id, version?} (id may come from the path) and stages
// the catalog package after its SHA-256 check.
func (s *Service) catalogPackage(w http.ResponseWriter, r *http.Request, id string) (*Package, func(), bool) {
	var b catalogBody
	if r.ContentLength != 0 && !admin.ReadJSON(w, r, &b) {
		return nil, nil, false
	}
	if id != "" {
		if b.ID != "" && b.ID != id {
			admin.WriteError(w, http.StatusBadRequest, "id in the body is not the plugin of the path")
			return nil, nil, false
		}
		b.ID = id
	}
	if !ValidID(b.ID) {
		admin.WriteError(w, http.StatusBadRequest, `send {"id": "<plugin id>", "version": "<optional>"}`)
		return nil, nil, false
	}
	ctx := r.Context()
	c := sharedCatalog()
	e, err := c.find(ctx, b.ID, b.Version)
	if err == nil {
		var raw []byte
		if raw, err = c.archive(ctx, e); err == nil {
			pkg, cleanup, err := s.stagePackage(bytes.NewReader(raw))
			if err == nil && pkg.Manifest.ID != e.ID {
				cleanup()
				err = refuse(502, "catalog entry %s holds plugin %s", e.ID, pkg.Manifest.ID)
			}
			if err == nil {
				return pkg, cleanup, true
			}
		}
	}
	s.writeErr(w, err)
	return nil, nil, false
}

// POST /api/admin/projects/{ref}/plugins/install-from-catalog[?dry_run=true]  {"id": "x", "version": "1.0.0"}
// The same install as a file install, after the package passed its SHA-256 check.
func (s *Service) apiInstallFromCatalog(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	pkg, cleanup, ok := s.catalogPackage(w, r, "")
	if !ok {
		return
	}
	defer cleanup()
	res, err := s.Install(context.WithoutCancel(r.Context()), p, pkg, flag(r, "dry_run"))
	if err != nil {
		s.writeErr(w, err)
		return
	}
	status := http.StatusCreated
	if res.DryRun {
		status = http.StatusOK
	}
	admin.WriteJSON(w, status, res)
}

// POST /api/admin/projects/{ref}/plugins/{id}/update-from-catalog[?approve_permissions=true&dry_run=true]  {"version": "1.1.0"}
func (s *Service) apiUpdateFromCatalog(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	pkg, cleanup, ok := s.catalogPackage(w, r, id)
	if !ok {
		return
	}
	defer cleanup()
	res, err := s.Update(context.WithoutCancel(r.Context()), p, id, pkg, flag(r, "approve_permissions"), flag(r, "dry_run"))
	if err != nil {
		s.writeErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, res)
}
