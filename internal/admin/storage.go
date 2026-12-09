package admin

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
	"github.com/kilerstack/kilerstack/internal/storage"
)

// Panel routes for Storage. They run as service_role, so RLS does not apply.
//
//	GET    /api/admin/projects/{ref}/storage/buckets
//	POST   /api/admin/projects/{ref}/storage/buckets                       {id, public, file_size_limit, allowed_mime_types}
//	PUT    /api/admin/projects/{ref}/storage/buckets/{bucket}              {public, file_size_limit, allowed_mime_types}
//	DELETE /api/admin/projects/{ref}/storage/buckets/{bucket}
//	POST   /api/admin/projects/{ref}/storage/buckets/{bucket}/empty
//	GET    /api/admin/projects/{ref}/storage/buckets/{bucket}/objects      ?prefix=&limit=&offset=&search=&sort=&order=
//	POST   /api/admin/projects/{ref}/storage/buckets/{bucket}/objects      ?path=&upsert=  (raw body, Content-Type)
//	GET    /api/admin/projects/{ref}/storage/buckets/{bucket}/object       ?path=&download=1
//	DELETE /api/admin/projects/{ref}/storage/buckets/{bucket}/object       ?path=
type storageAPI struct {
	a *app.App
}

func storageRoute(pattern string, f func(*storageAPI, http.ResponseWriter, *http.Request, *project.Project)) {
	Register(pattern, func(a *app.App) http.Handler {
		sa := &storageAPI{a: a}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, err := a.Manager.Get(r.Context(), r.PathValue("ref"))
			if err != nil {
				if errors.Is(err, project.ErrNotFound) {
					WriteError(w, http.StatusNotFound, "project not found")
				} else {
					WriteError(w, http.StatusInternalServerError, "cannot load project")
				}
				return
			}
			if p.Status == project.StatusCreating {
				WriteError(w, http.StatusConflict, "project is still being created")
				return
			}
			f(sa, w, r, p)
		})
	})
}

func init() {
	const base = "/api/admin/projects/{ref}/storage/buckets"
	storageRoute("GET "+base, (*storageAPI).listBuckets)
	storageRoute("POST "+base, (*storageAPI).createBucket)
	storageRoute("PUT "+base+"/{bucket}", (*storageAPI).updateBucket)
	storageRoute("DELETE "+base+"/{bucket}", (*storageAPI).deleteBucket)
	storageRoute("POST "+base+"/{bucket}/empty", (*storageAPI).emptyBucket)
	storageRoute("GET "+base+"/{bucket}/objects", (*storageAPI).listObjects)
	storageRoute("POST "+base+"/{bucket}/objects", (*storageAPI).uploadObject)
	storageRoute("GET "+base+"/{bucket}/object", (*storageAPI).downloadObject)
	storageRoute("DELETE "+base+"/{bucket}/object", (*storageAPI).deleteObject)
}

func (sa *storageAPI) svc() *storage.Service { return storage.Shared(sa.a) }

func writeStorageError(w http.ResponseWriter, err error) {
	status, msg := storage.ErrorStatus(err)
	WriteError(w, status, msg)
}

type bucketView struct {
	storage.Bucket
	storage.BucketStats
}

func (sa *storageAPI) listBuckets(w http.ResponseWriter, r *http.Request, p *project.Project) {
	svc := sa.svc()
	buckets, err := svc.ListBuckets(r.Context(), p, storage.ServiceActor(), storage.BucketListOptions{Limit: 1000})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	stats, err := svc.Stats(r.Context(), p)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	out := make([]bucketView, 0, len(buckets))
	for _, b := range buckets {
		out = append(out, bucketView{Bucket: b, BucketStats: stats[b.ID]})
	}
	WriteJSON(w, http.StatusOK, map[string]any{
		"buckets":        out,
		"max_file_bytes": svc.MaxFileSize(),
	})
}

func (sa *storageAPI) createBucket(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var body struct {
		ID               string          `json:"id"`
		Name             string          `json:"name"`
		Public           bool            `json:"public"`
		FileSizeLimit    json.RawMessage `json:"file_size_limit"`
		AllowedMimeTypes []string        `json:"allowed_mime_types"`
	}
	if !ReadJSON(w, r, &body) {
		return
	}
	limit, err := storage.DecodeSizeLimit(body.FileSizeLimit)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	spec := storage.BucketSpec{ID: body.ID, Name: body.Name, Public: body.Public, FileSizeLimit: limit, AllowedMimeTypes: body.AllowedMimeTypes}
	if err := sa.svc().CreateBucket(r.Context(), p, storage.ServiceActor(), spec); err != nil {
		writeStorageError(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, map[string]string{"id": spec.ID})
}

func (sa *storageAPI) updateBucket(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var raw map[string]json.RawMessage
	if !ReadJSON(w, r, &raw) {
		return
	}
	patch, err := storage.DecodeBucketPatch(raw)
	if err == nil {
		err = sa.svc().UpdateBucket(r.Context(), p, storage.ServiceActor(), r.PathValue("bucket"), patch)
	}
	if err != nil {
		writeStorageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (sa *storageAPI) deleteBucket(w http.ResponseWriter, r *http.Request, p *project.Project) {
	if err := sa.svc().DeleteBucket(r.Context(), p, storage.ServiceActor(), r.PathValue("bucket")); err != nil {
		writeStorageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (sa *storageAPI) emptyBucket(w http.ResponseWriter, r *http.Request, p *project.Project) {
	if err := sa.svc().EmptyBucket(r.Context(), p, storage.ServiceActor(), r.PathValue("bucket")); err != nil {
		writeStorageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (sa *storageAPI) listObjects(w http.ResponseWriter, r *http.Request, p *project.Project) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	entries, err := sa.svc().List(r.Context(), p, storage.ServiceActor(), r.PathValue("bucket"), storage.ListOptions{
		Prefix: q.Get("prefix"), Limit: limit, Offset: offset, Search: q.Get("search"),
		SortColumn: q.Get("sort"), SortOrder: q.Get("order"),
	})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, entries)
}

func (sa *storageAPI) uploadObject(w http.ResponseWriter, r *http.Request, p *project.Project) {
	name := r.URL.Query().Get("path")
	if name == "" {
		WriteError(w, http.StatusBadRequest, "query parameter path is required")
		return
	}
	svc := sa.svc()
	r.Body = http.MaxBytesReader(w, r.Body, svc.MaxFileSize()+1)
	ct := r.Header.Get("Content-Type")
	if ct == "" || strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
		ct = mime.TypeByExtension(path.Ext(name))
	}
	obj, err := svc.Upload(r.Context(), p, storage.ServiceActor(), r.PathValue("bucket"), name, r.Body, storage.UploadOptions{
		Upsert:      r.URL.Query().Get("upsert") == "true",
		ContentType: ct,
		Size:        r.ContentLength,
	})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, map[string]string{"id": obj.ID, "path": obj.Name})
}

func (sa *storageAPI) downloadObject(w http.ResponseWriter, r *http.Request, p *project.Project) {
	name := r.URL.Query().Get("path")
	if name == "" {
		WriteError(w, http.StatusBadRequest, "query parameter path is required")
		return
	}
	sa.svc().ServeDownload(w, r, p, storage.ServiceActor(), r.PathValue("bucket"), name)
}

func (sa *storageAPI) deleteObject(w http.ResponseWriter, r *http.Request, p *project.Project) {
	name := r.URL.Query().Get("path")
	if name == "" {
		WriteError(w, http.StatusBadRequest, "query parameter path is required")
		return
	}
	gone, err := sa.svc().Remove(r.Context(), p, storage.ServiceActor(), r.PathValue("bucket"), []string{name})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if len(gone) == 0 {
		WriteError(w, http.StatusNotFound, "Object not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
