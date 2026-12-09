package admin

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/project"
	"github.com/kilerstack/kilerstack/internal/storage"
)

// More panel routes for Storage (the logic lives in internal/storage/admin_panel_*.go).
//
//	GET    /api/admin/projects/{ref}/storage/settings
//	PUT    /api/admin/projects/{ref}/storage/settings                      {max_file_bytes}
//	POST   /api/admin/projects/{ref}/storage/buckets/{bucket}/sign         {path, expires_in}
//	POST   /api/admin/projects/{ref}/storage/buckets/{bucket}/move         {from, to, to_bucket, folder}
//	POST   /api/admin/projects/{ref}/storage/buckets/{bucket}/remove       {paths, folders}
//	GET    /api/admin/projects/{ref}/storage/buckets/{bucket}/object-head  ?path=&max=
//	GET    /api/admin/projects/{ref}/storage/policies
//	POST   /api/admin/projects/{ref}/storage/policies                      {template, bucket} or {table, name, command, roles, using, check}; ?dry=true only returns the SQL
//	DELETE /api/admin/projects/{ref}/storage/policies                      ?table=&name=
func init() {
	const base = "/api/admin/projects/{ref}/storage"
	storageRoute("GET "+base+"/settings", (*storageAPI).getSettings)
	storageRoute("PUT "+base+"/settings", (*storageAPI).putSettings)
	storageRoute("POST "+base+"/buckets/{bucket}/sign", (*storageAPI).signObject)
	storageRoute("POST "+base+"/buckets/{bucket}/move", (*storageAPI).moveObject)
	storageRoute("POST "+base+"/buckets/{bucket}/remove", (*storageAPI).removeMany)
	storageRoute("GET "+base+"/buckets/{bucket}/object-head", (*storageAPI).objectHead)
	storageRoute("GET "+base+"/policies", (*storageAPI).listPolicies)
	storageRoute("POST "+base+"/policies", (*storageAPI).createPolicy)
	storageRoute("DELETE "+base+"/policies", (*storageAPI).dropPolicy)
}

func (sa *storageAPI) getSettings(w http.ResponseWriter, r *http.Request, p *project.Project) {
	WriteJSON(w, http.StatusOK, map[string]any{
		"max_file_bytes":     sa.svc().MaxFileSize(),
		"default_file_bytes": storage.DefaultFileSizeLimit,
		"max_allowed_bytes":  storage.MaxAllowedFileSize,
	})
}

func (sa *storageAPI) putSettings(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		MaxFileBytes int64 `json:"max_file_bytes"`
	}
	if !ReadJSON(w, r, &b) {
		return
	}
	if err := sa.svc().SetMaxFileSize(r.Context(), b.MaxFileBytes); err != nil {
		writeStorageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (sa *storageAPI) signObject(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Path      string `json:"path"`
		ExpiresIn int64  `json:"expires_in"`
	}
	if !ReadJSON(w, r, &b) {
		return
	}
	if b.ExpiresIn <= 0 {
		b.ExpiresIn = 3600
	}
	path, err := sa.svc().SignDownload(r.Context(), p, r.PathValue("bucket"), b.Path, time.Duration(b.ExpiresIn)*time.Second)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// The path is relative to <project URL>/storage/v1.
	WriteJSON(w, http.StatusOK, map[string]string{"path": path, "url": sa.a.Manager.ProjectURL(p.Ref) + "/storage/v1" + path})
}

func (sa *storageAPI) moveObject(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		From     string `json:"from"`
		To       string `json:"to"`
		ToBucket string `json:"to_bucket"`
		Folder   bool   `json:"folder"`
	}
	if !ReadJSON(w, r, &b) {
		return
	}
	src := r.PathValue("bucket")
	dst := b.ToBucket
	if dst == "" {
		dst = src
	}
	svc := sa.svc()
	if b.Folder {
		n, err := svc.MoveFolder(r.Context(), p, src, b.From, dst, b.To)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]int{"moved": n})
		return
	}
	if err := svc.Move(r.Context(), p, storage.ServiceActor(), src, b.From, dst, b.To); err != nil {
		writeStorageError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]int{"moved": 1})
}

func (sa *storageAPI) removeMany(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Paths   []string `json:"paths"`
		Folders []string `json:"folders"`
	}
	if !ReadJSON(w, r, &b) {
		return
	}
	if len(b.Paths)+len(b.Folders) > 1000 {
		WriteError(w, http.StatusBadRequest, "Delete at most 1000 items at once")
		return
	}
	svc := sa.svc()
	bucket := r.PathValue("bucket")
	total := 0
	if len(b.Paths) > 0 {
		gone, err := svc.Remove(r.Context(), p, storage.ServiceActor(), bucket, b.Paths)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		total += len(gone)
	}
	for _, f := range b.Folders {
		n, err := svc.RemoveFolder(r.Context(), p, bucket, f)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		total += n
	}
	WriteJSON(w, http.StatusOK, map[string]int{"removed": total})
}

func (sa *storageAPI) objectHead(w http.ResponseWriter, r *http.Request, p *project.Project) {
	name := r.URL.Query().Get("path")
	if name == "" {
		WriteError(w, http.StatusBadRequest, "query parameter path is required")
		return
	}
	max, _ := strconv.Atoi(r.URL.Query().Get("max"))
	if max <= 0 || max > 256<<10 {
		max = 64 << 10
	}
	h, err := sa.svc().ReadHead(r.Context(), p, r.PathValue("bucket"), name, max)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, h)
}

func (sa *storageAPI) listPolicies(w http.ResponseWriter, r *http.Request, p *project.Project) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	conn, err := sa.a.Manager.AdminConn(ctx, p.DBName)
	if err != nil {
		WriteError(w, http.StatusServiceUnavailable, "project database is not reachable")
		return
	}
	defer conn.Close(context.WithoutCancel(ctx))
	rows, err := storage.ListPolicies(ctx, conn)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"policies": rows, "templates": storage.PolicyTemplates()})
}

func (sa *storageAPI) createPolicy(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Template string `json:"template"`
		Bucket   string `json:"bucket"`
		storage.PolicySpec
	}
	if !ReadJSON(w, r, &b) {
		return
	}
	spec := b.PolicySpec
	if b.Template != "" {
		s, err := storage.PolicyFromTemplate(b.Template, b.Bucket)
		if err != nil {
			writeStorageError(w, err)
			return
		}
		spec = s
		if strings.TrimSpace(b.Name) != "" {
			spec.Name = b.Name
		}
	}
	if err := spec.Validate(); err != nil {
		writeStorageError(w, err)
		return
	}
	sql := spec.SQL()
	if r.URL.Query().Get("dry") == "true" {
		WriteJSON(w, http.StatusOK, map[string]any{"sql": sql, "spec": spec})
		return
	}
	if !sa.execAdminSQL(w, r, p, sql) {
		return
	}
	WriteJSON(w, http.StatusCreated, map[string]any{"sql": sql, "spec": spec})
}

func (sa *storageAPI) dropPolicy(w http.ResponseWriter, r *http.Request, p *project.Project) {
	sql, err := storage.DropPolicySQL(r.URL.Query().Get("table"), r.URL.Query().Get("name"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if !sa.execAdminSQL(w, r, p, sql) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// execAdminSQL runs one statement as supabase_admin. It writes the error and
// returns false when it fails.
func (sa *storageAPI) execAdminSQL(w http.ResponseWriter, r *http.Request, p *project.Project, sql string) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	conn, err := sa.a.Manager.AdminConn(ctx, p.DBName)
	if err != nil {
		WriteError(w, http.StatusServiceUnavailable, "project database is not reachable")
		return false
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, sql); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return false
	}
	return true
}
