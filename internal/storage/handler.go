package storage

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/project"
)

// handler serves /storage/v1/* for one project at a time (the gateway has
// already resolved the project and checked the apikey).
type handler struct {
	svc *Service
}

// skipAPIKey lists requests that carry no apikey: public objects and
// signed URLs (the token in the query is the credential).
func skipAPIKey(r *http.Request) bool {
	rest := strings.TrimPrefix(r.URL.Path, apiPrefix+"/")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if strings.HasPrefix(rest, "object/public/") || strings.HasPrefix(rest, "object/info/public/") {
			return true
		}
		if strings.HasPrefix(rest, "object/sign/") && r.URL.Query().Get("token") != "" {
			return true
		}
		// An <img> tag cannot send a header: public and signed image URLs need no key.
		if strings.HasPrefix(rest, "render/image/public/") {
			return true
		}
		if strings.HasPrefix(rest, "render/image/sign/") && r.URL.Query().Get("token") != "" {
			return true
		}
	case http.MethodPut:
		if strings.HasPrefix(rest, "object/upload/sign/") && r.URL.Query().Get("token") != "" {
			return true
		}
	}
	return false
}

// ServeProject implements gateway.Handler.
func (h *handler) ServeProject(w http.ResponseWriter, r *http.Request, p *project.Project) {
	rest := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, apiPrefix), "/")
	segs := strings.Split(rest, "/")
	switch segs[0] {
	case "bucket":
		h.buckets(w, r, p, segs[1:])
	case "object":
		h.objects(w, r, p, segs[1:])
	case "render":
		h.render(w, r, p, segs[1:])
	case "upload":
		if len(segs) >= 2 && segs[1] == "resumable" {
			h.tus(w, r, p, segs[2:])
			return
		}
		writeError(w, newErr(http.StatusNotFound, "not_found", "Route not found"))
	case "s3":
		writeError(w, newErr(http.StatusNotImplemented, "not_implemented", "The S3 protocol is not supported by kilerstack"))
	default:
		writeError(w, newErr(http.StatusNotFound, "not_found", "Route not found"))
	}
}

func methodNotAllowed(w http.ResponseWriter) {
	writeError(w, newErr(http.StatusMethodNotAllowed, "InvalidRequest", "Method not allowed"))
}

// readJSON decodes a small JSON body (at most 1 MB).
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			writeError(w, badRequest("Request body is empty"))
		} else {
			writeError(w, badRequest("Invalid JSON body: "+err.Error()))
		}
		return false
	}
	return true
}

// ---- buckets ----

func (h *handler) buckets(w http.ResponseWriter, r *http.Request, p *project.Project, sub []string) {
	actor, aerr := actorFromRequest(r, p)
	if aerr != nil {
		writeError(w, aerr)
		return
	}
	ctx := r.Context()
	if len(sub) == 0 || (len(sub) == 1 && sub[0] == "") {
		switch r.Method {
		case http.MethodGet:
			q := r.URL.Query()
			limit, _ := strconv.Atoi(q.Get("limit"))
			offset, _ := strconv.Atoi(q.Get("offset"))
			list, err := h.svc.ListBuckets(ctx, p, actor, BucketListOptions{
				Limit: limit, Offset: offset, Search: q.Get("search"),
				SortColumn: q.Get("sortColumn"), SortOrder: q.Get("sortOrder"),
			})
			if err != nil {
				writeError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, list)
		case http.MethodPost:
			var body struct {
				ID               string          `json:"id"`
				Name             string          `json:"name"`
				Public           bool            `json:"public"`
				FileSizeLimit    json.RawMessage `json:"file_size_limit"`
				AllowedMimeTypes []string        `json:"allowed_mime_types"`
			}
			if !readJSON(w, r, &body) {
				return
			}
			lim, err := decodeSizeLimit(body.FileSizeLimit)
			if err != nil {
				writeError(w, err)
				return
			}
			spec := BucketSpec{ID: body.ID, Name: body.Name, Public: body.Public, FileSizeLimit: lim, AllowedMimeTypes: body.AllowedMimeTypes}
			if err := h.svc.CreateBucket(ctx, p, actor, spec); err != nil {
				writeError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"name": firstNonEmpty(spec.ID, spec.Name)})
		default:
			methodNotAllowed(w)
		}
		return
	}
	id := sub[0]
	if len(sub) == 2 && sub[1] == "empty" {
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		if err := h.svc.EmptyBucket(ctx, p, actor, id); err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"message": "Successfully emptied"})
		return
	}
	if len(sub) != 1 {
		writeError(w, newErr(http.StatusNotFound, "not_found", "Route not found"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		b, err := h.svc.GetBucket(ctx, p, actor, id)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, b)
	case http.MethodPut:
		var raw map[string]json.RawMessage
		if !readJSON(w, r, &raw) {
			return
		}
		patch, err := decodeBucketPatch(raw)
		if err == nil {
			err = h.svc.UpdateBucket(ctx, p, actor, id, patch)
		}
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"message": "Successfully updated"})
	case http.MethodDelete:
		if err := h.svc.DeleteBucket(ctx, p, actor, id); err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"message": "Successfully deleted"})
	default:
		methodNotAllowed(w)
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ---- objects: routing ----

// bucketAndName splits path segments into a bucket id and an object name.
func bucketAndName(sub []string) (bucket, name string) {
	if len(sub) == 0 {
		return "", ""
	}
	return sub[0], strings.Join(sub[1:], "/")
}

func (h *handler) objects(w http.ResponseWriter, r *http.Request, p *project.Project, sub []string) {
	if len(sub) == 0 || sub[0] == "" {
		writeError(w, newErr(http.StatusNotFound, "not_found", "Route not found"))
		return
	}
	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch sub[0] {
	case "list":
		if r.Method == http.MethodPost && len(sub) >= 2 {
			h.list(w, r, p, sub[1])
			return
		}
	case "move":
		if r.Method == http.MethodPost && len(sub) == 1 {
			h.moveCopy(w, r, p, true)
			return
		}
	case "copy":
		if r.Method == http.MethodPost && len(sub) == 1 {
			h.moveCopy(w, r, p, false)
			return
		}
	case "public", "authenticated":
		if get && len(sub) >= 3 {
			h.download(w, r, p, sub[0], sub[1], strings.Join(sub[2:], "/"), nil)
			return
		}
	case "info":
		if get && len(sub) >= 3 {
			mode := "authenticated"
			rest := sub[1:]
			if rest[0] == "public" || rest[0] == "authenticated" {
				mode, rest = rest[0], rest[1:]
			}
			if len(rest) >= 2 {
				h.info(w, r, p, mode, rest[0], strings.Join(rest[1:], "/"))
				return
			}
		}
	case "sign":
		switch {
		case r.Method == http.MethodPost && len(sub) == 2:
			h.signMany(w, r, p, sub[1])
			return
		case r.Method == http.MethodPost && len(sub) >= 3:
			h.signOne(w, r, p, sub[1], strings.Join(sub[2:], "/"))
			return
		case get && len(sub) >= 3:
			h.signedDownload(w, r, p, sub[1], strings.Join(sub[2:], "/"))
			return
		}
	case "upload":
		if len(sub) >= 4 && sub[1] == "sign" {
			switch r.Method {
			case http.MethodPost:
				h.createSignedUpload(w, r, p, sub[2], strings.Join(sub[3:], "/"))
				return
			case http.MethodPut:
				h.signedUpload(w, r, p, sub[2], strings.Join(sub[3:], "/"))
				return
			}
		}
	}
	// Anything else is {bucket} or {bucket}/{path...}.
	bucket, name := bucketAndName(sub)
	switch {
	case (r.Method == http.MethodPost || r.Method == http.MethodPut) && name != "":
		h.upload(w, r, p, bucket, name)
	case get && name != "":
		h.download(w, r, p, "authenticated", bucket, name, nil)
	case r.Method == http.MethodDelete && name == "":
		h.removeMany(w, r, p, bucket)
	case r.Method == http.MethodDelete:
		h.removeOne(w, r, p, bucket, name)
	default:
		methodNotAllowed(w)
	}
}

// ---- upload ----

type uploadRequest struct {
	body         io.Reader
	contentType  string
	cacheControl string
	userMeta     json.RawMessage
}

// parseUpload reads the two upload shapes of supabase-js: multipart form
// data (Blob, File) and a raw body with its own Content-Type. The file part
// is not buffered: body streams from the request.
func parseUpload(r *http.Request) (*uploadRequest, error) {
	u := &uploadRequest{}
	mt, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if strings.HasPrefix(mt, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return nil, badRequest("Multipart body has no boundary")
		}
		mr := multipart.NewReader(r.Body, boundary)
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				return nil, badRequest("No file found in the multipart body")
			}
			if err != nil {
				return nil, badRequest("Invalid multipart body: " + err.Error())
			}
			switch part.FormName() {
			case "cacheControl":
				b, _ := io.ReadAll(io.LimitReader(part, 1024))
				u.cacheControl = normalizeCacheControl(string(b))
				continue
			case "metadata":
				b, _ := io.ReadAll(io.LimitReader(part, 64<<10))
				if json.Valid(b) {
					u.userMeta = b
				}
				continue
			}
			if part.FileName() == "" && part.FormName() != "" && part.FormName() != "file" {
				continue // an unknown text field
			}
			u.body = part
			u.contentType = part.Header.Get("Content-Type")
			return u, nil
		}
	}
	u.body = r.Body
	u.contentType = r.Header.Get("Content-Type")
	u.cacheControl = normalizeCacheControl(r.Header.Get("Cache-Control"))
	if x := r.Header.Get("x-metadata"); x != "" {
		if b, err := base64.StdEncoding.DecodeString(x); err == nil && json.Valid(b) {
			u.userMeta = b
		}
	}
	return u, nil
}

// normalizeCacheControl turns "3600" into "max-age=3600".
func normalizeCacheControl(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if _, err := strconv.Atoi(v); err == nil {
		return "max-age=" + v
	}
	return v
}

func upsertHeader(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("x-upsert")), "true")
}

func (h *handler) upload(w http.ResponseWriter, r *http.Request, p *project.Project, bucket, name string) {
	actor, aerr := actorFromRequest(r, p)
	if aerr != nil {
		writeError(w, aerr)
		return
	}
	// PUT replaces an object, as supabase-js update() expects.
	upsert := upsertHeader(r) || r.Method == http.MethodPut
	h.doUpload(w, r, p, actor, bucket, name, upsert, "")
}

func (h *handler) doUpload(w http.ResponseWriter, r *http.Request, p *project.Project, actor *Actor, bucket, name string, upsert bool, ownerSub string) {
	if r.ContentLength > h.svc.limit()+(1<<20) {
		writeError(w, errTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, h.svc.limit()+(1<<20))
	up, err := parseUpload(r)
	if err != nil {
		writeError(w, err)
		return
	}
	size := int64(-1)
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); !strings.HasPrefix(mt, "multipart/") {
		size = r.ContentLength
	}
	ct := up.contentType
	if ct == "" {
		ct = mime.TypeByExtension(path.Ext(name))
	}
	obj, err := h.svc.Upload(r.Context(), p, actor, bucket, name, up.body, UploadOptions{
		Upsert: upsert, ContentType: ct, CacheControl: up.cacheControl, UserMetadata: up.userMeta,
		Size: size, OwnerSub: ownerSub,
	})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"Id": obj.ID, "Key": bucket + "/" + name})
}

// ---- download ----

// download serves an object. mode "public" needs a public bucket and no
// credentials; "authenticated" runs RLS as the caller; "signed" has been
// checked by the caller (token) and reads without RLS.
// lookup finds the object of a request by access mode: public (a public bucket), signed (the token was
// checked by the caller) or authenticated (RLS for the caller; pass actor to skip reading the headers).
func (h *handler) lookup(r *http.Request, p *project.Project, mode, bucket, name string, actor *Actor) (*Object, error) {
	switch mode {
	case "public":
		public, err := h.svc.IsPublicBucket(r.Context(), p, bucket)
		if err != nil {
			return nil, err
		}
		if !public {
			return nil, errBucketNotFound
		}
		return h.svc.FindObject(r.Context(), p, nil, bucket, name)
	case "signed":
		return h.svc.FindObject(r.Context(), p, nil, bucket, name)
	}
	if actor == nil {
		var aerr *apiError
		if actor, aerr = actorFromRequest(r, p); aerr != nil {
			return nil, aerr
		}
	}
	return h.svc.FindObject(r.Context(), p, actor, bucket, name)
}

func (h *handler) download(w http.ResponseWriter, r *http.Request, p *project.Project, mode, bucket, name string, actor *Actor) {
	obj, err := h.lookup(r, p, mode, bucket, name, actor)
	if err != nil {
		writeError(w, err)
		return
	}
	f, err := h.svc.openFile(p.Ref, obj)
	if err != nil {
		writeError(w, err)
		return
	}
	defer f.Close()

	m := obj.meta()
	ct := m.Mimetype
	if ct == "" {
		ct = "application/octet-stream"
	}
	hd := w.Header()
	hd.Set("Content-Type", ct)
	if m.CacheControl != "" {
		hd.Set("Cache-Control", m.CacheControl)
	}
	if m.ETag != "" {
		hd.Set("ETag", m.ETag)
	}
	hd.Set("X-Content-Type-Options", "nosniff")
	if riskyType(ct) {
		// Keep uploaded HTML and SVG from running scripts on the project origin.
		hd.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox")
	}
	if q := r.URL.Query(); q.Has("download") {
		fn := q.Get("download")
		if fn == "" || fn == "true" {
			fn = path.Base(obj.Name)
		}
		hd.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fn}))
	}
	mod := time.Now()
	if obj.UpdatedAt != nil {
		mod = *obj.UpdatedAt
	}
	http.ServeContent(w, r, "", mod, f)
}

func (h *handler) info(w http.ResponseWriter, r *http.Request, p *project.Project, mode, bucket, name string) {
	var obj *Object
	var err error
	if mode == "public" {
		var public bool
		if public, err = h.svc.IsPublicBucket(r.Context(), p, bucket); err == nil {
			if !public {
				err = errBucketNotFound
			} else {
				obj, err = h.svc.FindObject(r.Context(), p, nil, bucket, name)
			}
		}
	} else {
		actor, aerr := actorFromRequest(r, p)
		if aerr != nil {
			writeError(w, aerr)
			return
		}
		obj, err = h.svc.FindObject(r.Context(), p, actor, bucket, name)
	}
	if err != nil {
		writeError(w, err)
		return
	}
	m := obj.meta()
	var meta any
	_ = json.Unmarshal(obj.Metadata, &meta)
	writeJSON(w, http.StatusOK, map[string]any{
		"id": obj.ID, "name": obj.Name, "version": obj.Version, "bucket_id": obj.BucketID,
		"size": m.Size, "content_type": m.Mimetype, "cache_control": m.CacheControl, "etag": m.ETag,
		"metadata": meta, "created_at": obj.CreatedAt, "last_modified": obj.UpdatedAt,
	})
}

// ---- delete, list, move, copy ----

func (h *handler) removeMany(w http.ResponseWriter, r *http.Request, p *project.Project, bucket string) {
	actor, aerr := actorFromRequest(r, p)
	if aerr != nil {
		writeError(w, aerr)
		return
	}
	var body struct {
		Prefixes []string `json:"prefixes"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if len(body.Prefixes) > 1000 {
		writeError(w, badRequest("Delete at most 1000 objects per request"))
		return
	}
	out, err := h.svc.Remove(r.Context(), p, actor, bucket, body.Prefixes)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *handler) removeOne(w http.ResponseWriter, r *http.Request, p *project.Project, bucket, name string) {
	actor, aerr := actorFromRequest(r, p)
	if aerr != nil {
		writeError(w, aerr)
		return
	}
	out, err := h.svc.Remove(r.Context(), p, actor, bucket, []string{name})
	if err != nil {
		writeError(w, err)
		return
	}
	if len(out) == 0 {
		writeError(w, errObjectNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "Successfully deleted"})
}

func (h *handler) list(w http.ResponseWriter, r *http.Request, p *project.Project, bucket string) {
	actor, aerr := actorFromRequest(r, p)
	if aerr != nil {
		writeError(w, aerr)
		return
	}
	var body struct {
		Prefix string `json:"prefix"`
		Limit  int    `json:"limit"`
		Offset int    `json:"offset"`
		Search string `json:"search"`
		SortBy struct {
			Column string `json:"column"`
			Order  string `json:"order"`
		} `json:"sortBy"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	out, err := h.svc.List(r.Context(), p, actor, bucket, ListOptions{
		Prefix: body.Prefix, Limit: body.Limit, Offset: body.Offset, Search: body.Search,
		SortColumn: body.SortBy.Column, SortOrder: body.SortBy.Order,
	})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *handler) moveCopy(w http.ResponseWriter, r *http.Request, p *project.Project, move bool) {
	actor, aerr := actorFromRequest(r, p)
	if aerr != nil {
		writeError(w, aerr)
		return
	}
	var body struct {
		BucketID          string `json:"bucketId"`
		SourceKey         string `json:"sourceKey"`
		DestinationKey    string `json:"destinationKey"`
		DestinationBucket string `json:"destinationBucket"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.BucketID == "" || body.SourceKey == "" || body.DestinationKey == "" {
		writeError(w, badRequest("bucketId, sourceKey and destinationKey are required"))
		return
	}
	dst := firstNonEmpty(body.DestinationBucket, body.BucketID)
	if move {
		if err := h.svc.Move(r.Context(), p, actor, body.BucketID, body.SourceKey, dst, body.DestinationKey); err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"message": "Successfully moved"})
		return
	}
	obj, err := h.svc.Copy(r.Context(), p, actor, body.BucketID, body.SourceKey, dst, body.DestinationKey, upsertHeader(r))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"Id": obj.ID, "Key": dst + "/" + body.DestinationKey})
}

// ---- signed URLs ----

const (
	maxSignedTTL   = 10 * 365 * 24 * time.Hour
	uploadTokenTTL = 2 * time.Hour
)

func ttlFromSeconds(sec int64) (time.Duration, *apiError) {
	if sec <= 0 {
		return 0, badRequest("expiresIn must be a positive number of seconds")
	}
	d := time.Duration(min(sec, int64(maxSignedTTL/time.Second))) * time.Second
	return d, nil
}

func signedPath(bucket, name, token string) string {
	// The path stays unescaped: supabase-js runs encodeURI on the whole URL.
	return "/object/sign/" + bucket + "/" + name + "?token=" + url.QueryEscape(token)
}

func (h *handler) signOne(w http.ResponseWriter, r *http.Request, p *project.Project, bucket, name string) {
	actor, aerr := actorFromRequest(r, p)
	if aerr != nil {
		writeError(w, aerr)
		return
	}
	var body struct {
		ExpiresIn int64 `json:"expiresIn"`
		Transform *struct {
			Width   int    `json:"width"`
			Height  int    `json:"height"`
			Resize  string `json:"resize"`
			Format  string `json:"format"`
			Quality int    `json:"quality"`
		} `json:"transform"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	ttl, terr := ttlFromSeconds(body.ExpiresIn)
	if terr != nil {
		writeError(w, terr)
		return
	}
	claims := signedClaims{URL: bucket + "/" + name, Kind: kindDownload}
	if t := body.Transform; t != nil {
		q := url.Values{}
		if t.Width > 0 {
			q.Set("width", strconv.Itoa(t.Width))
		}
		if t.Height > 0 {
			q.Set("height", strconv.Itoa(t.Height))
		}
		if t.Resize != "" {
			q.Set("resize", t.Resize)
		}
		if t.Quality > 0 {
			q.Set("quality", strconv.Itoa(t.Quality))
		}
		if t.Format != "" {
			q.Set("format", t.Format)
		}
		o, perr := parseTransform(q)
		if perr != nil {
			writeError(w, perr)
			return
		}
		if o != nil {
			claims.Transform = o.encode()
		}
	}
	if _, err := h.svc.FindObject(r.Context(), p, actor, bucket, name); err != nil {
		writeError(w, err)
		return
	}
	tok, err := signToken(p, claims, ttl)
	if err != nil {
		writeError(w, err)
		return
	}
	u := signedPath(bucket, name, tok)
	if claims.Transform != "" {
		u = "/render/image/sign/" + strings.TrimPrefix(u, "/object/sign/")
	}
	writeJSON(w, http.StatusOK, map[string]string{"signedURL": u})
}

func (h *handler) signMany(w http.ResponseWriter, r *http.Request, p *project.Project, bucket string) {
	actor, aerr := actorFromRequest(r, p)
	if aerr != nil {
		writeError(w, aerr)
		return
	}
	var body struct {
		ExpiresIn int64    `json:"expiresIn"`
		Paths     []string `json:"paths"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	ttl, terr := ttlFromSeconds(body.ExpiresIn)
	if terr != nil {
		writeError(w, terr)
		return
	}
	if len(body.Paths) > 1000 {
		writeError(w, badRequest("Sign at most 1000 paths per request"))
		return
	}
	visible, err := h.svc.VisibleNames(r.Context(), p, actor, bucket, body.Paths)
	if err != nil {
		writeError(w, err)
		return
	}
	type item struct {
		Error     *string `json:"error"`
		Path      string  `json:"path"`
		SignedURL *string `json:"signedURL"`
	}
	out := make([]item, 0, len(body.Paths))
	for _, name := range body.Paths {
		it := item{Path: name}
		if !visible[name] {
			msg := "Either the object does not exist or you do not have access to it"
			it.Error = &msg
		} else {
			tok, err := signToken(p, signedClaims{URL: bucket + "/" + name, Kind: kindDownload}, ttl)
			if err != nil {
				writeError(w, err)
				return
			}
			u := signedPath(bucket, name, tok)
			it.SignedURL = &u
		}
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *handler) signedDownload(w http.ResponseWriter, r *http.Request, p *project.Project, bucket, name string) {
	tok := r.URL.Query().Get("token")
	if tok == "" {
		writeError(w, badRequest("Missing token"))
		return
	}
	if _, err := verifyToken(p, tok, kindDownload, bucket, name); err != nil {
		writeError(w, err)
		return
	}
	h.download(w, r, p, "signed", bucket, name, nil)
}

func (h *handler) createSignedUpload(w http.ResponseWriter, r *http.Request, p *project.Project, bucket, name string) {
	actor, aerr := actorFromRequest(r, p)
	if aerr != nil {
		writeError(w, aerr)
		return
	}
	upsert := upsertHeader(r)
	if err := h.svc.CanUpload(r.Context(), p, actor, bucket, name, upsert); err != nil {
		writeError(w, err)
		return
	}
	tok, err := signToken(p, signedClaims{URL: bucket + "/" + name, Kind: kindUpload, Owner: actor.Sub, Upsert: upsert}, uploadTokenTTL)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"url": "/object/upload/sign/" + bucket + "/" + name + "?token=" + url.QueryEscape(tok),
	})
}

func (h *handler) signedUpload(w http.ResponseWriter, r *http.Request, p *project.Project, bucket, name string) {
	tok := r.URL.Query().Get("token")
	if tok == "" {
		writeError(w, badRequest("Missing token"))
		return
	}
	c, err := verifyToken(p, tok, kindUpload, bucket, name)
	if err != nil {
		writeError(w, err)
		return
	}
	h.doUpload(w, r, p, nil, bucket, name, c.Upsert, c.Owner)
}
