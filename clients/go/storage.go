package kilerstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Storage is the client of /storage/v1.
type Storage struct{ c *Client }

func (s *Storage) base() string { return s.c.baseURL + "/storage/v1" }

// BucketInfo is a Storage bucket.
type BucketInfo struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Owner            string     `json:"owner"`
	Public           bool       `json:"public"`
	FileSizeLimit    *int64     `json:"file_size_limit"`
	AllowedMimeTypes []string   `json:"allowed_mime_types"`
	CreatedAt        *time.Time `json:"created_at"`
	UpdatedAt        *time.Time `json:"updated_at"`
}

// BucketOptions are the settings of CreateBucket and UpdateBucket.
type BucketOptions struct {
	Public           bool
	FileSizeLimit    int64    // bytes; 0 means no limit of its own
	AllowedMimeTypes []string // empty means every type; "image/*" patterns work
}

func (o BucketOptions) body(id string) map[string]any {
	m := map[string]any{"id": id, "name": id, "public": o.Public}
	if o.FileSizeLimit > 0 {
		m["file_size_limit"] = o.FileSizeLimit
	}
	if len(o.AllowedMimeTypes) > 0 {
		m["allowed_mime_types"] = o.AllowedMimeTypes
	}
	return m
}

// ListBuckets returns all buckets the caller can see.
func (s *Storage) ListBuckets(ctx context.Context) ([]BucketInfo, error) {
	var out []BucketInfo
	_, err := s.c.doJSON(ctx, ServiceStorage, http.MethodGet, s.base()+"/bucket", s.c.bearer(ctx), nil, &out, nil)
	return out, err
}

// GetBucket returns one bucket.
func (s *Storage) GetBucket(ctx context.Context, id string) (*BucketInfo, error) {
	var out BucketInfo
	_, err := s.c.doJSON(ctx, ServiceStorage, http.MethodGet, s.base()+"/bucket/"+url.PathEscape(id), s.c.bearer(ctx), nil, &out, nil)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateBucket creates a bucket. The id is also its name.
func (s *Storage) CreateBucket(ctx context.Context, id string, o BucketOptions) error {
	_, err := s.c.doJSON(ctx, ServiceStorage, http.MethodPost, s.base()+"/bucket", s.c.bearer(ctx), o.body(id), nil, nil)
	return err
}

// UpdateBucket changes the settings of a bucket.
func (s *Storage) UpdateBucket(ctx context.Context, id string, o BucketOptions) error {
	b := o.body(id)
	delete(b, "id")
	delete(b, "name")
	_, err := s.c.doJSON(ctx, ServiceStorage, http.MethodPut, s.base()+"/bucket/"+url.PathEscape(id), s.c.bearer(ctx), b, nil, nil)
	return err
}

// EmptyBucket deletes every object of a bucket.
func (s *Storage) EmptyBucket(ctx context.Context, id string) error {
	_, err := s.c.doJSON(ctx, ServiceStorage, http.MethodPost, s.base()+"/bucket/"+url.PathEscape(id)+"/empty", s.c.bearer(ctx), map[string]any{}, nil, nil)
	return err
}

// DeleteBucket deletes an empty bucket.
func (s *Storage) DeleteBucket(ctx context.Context, id string) error {
	_, err := s.c.doJSON(ctx, ServiceStorage, http.MethodDelete, s.base()+"/bucket/"+url.PathEscape(id), s.c.bearer(ctx), nil, nil, nil)
	return err
}

// From returns the file API of one bucket.
func (s *Storage) From(bucket string) *FileAPI { return &FileAPI{s: s, bucket: bucket} }

// FileAPI works on the objects of one bucket.
type FileAPI struct {
	s      *Storage
	bucket string
}

// FileOptions are the options of Upload and Update.
type FileOptions struct {
	ContentType  string // default: sniffed from the file name, else application/octet-stream
	CacheControl string // seconds, as "3600", or a full value such as "max-age=3600"
	Upsert       bool
}

// UploadResult is the answer of Upload and Update.
type UploadResult struct {
	ID       string `json:"Id"`
	Key      string `json:"Key"` // "<bucket>/<path>"
	Path     string `json:"-"`
	FullPath string `json:"-"`
}

func (f *FileAPI) objectURL(path string) string {
	return f.s.base() + "/object/" + url.PathEscape(f.bucket) + "/" + escapePath(path)
}

func (f *FileAPI) write(ctx context.Context, method, path string, body io.Reader, o *FileOptions) (*UploadResult, error) {
	if o == nil {
		o = &FileOptions{}
	}
	req, err := f.s.c.newRequest(ctx, method, f.objectURL(path), body, f.s.c.bearer(ctx))
	if err != nil {
		return nil, err
	}
	ct := o.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	req.Header.Set("Content-Type", ct)
	if o.CacheControl != "" {
		cc := o.CacheControl
		if _, err := strconv.Atoi(cc); err == nil {
			cc = "max-age=" + cc
		}
		req.Header.Set("Cache-Control", cc)
	}
	if o.Upsert {
		req.Header.Set("x-upsert", "true")
	}
	res, err := f.s.c.do(req, ServiceStorage)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var out UploadResult
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("kilerstack storage: decode answer: %w", err)
	}
	out.Path = strings.TrimPrefix(path, "/")
	out.FullPath = f.bucket + "/" + out.Path
	return &out, nil
}

// Upload stores a new object. It fails when the path exists, unless Upsert is set.
func (f *FileAPI) Upload(ctx context.Context, path string, body io.Reader, o *FileOptions) (*UploadResult, error) {
	return f.write(ctx, http.MethodPost, path, body, o)
}

// Update replaces an existing object.
func (f *FileAPI) Update(ctx context.Context, path string, body io.Reader, o *FileOptions) (*UploadResult, error) {
	return f.write(ctx, http.MethodPut, path, body, o)
}

// Transform describes an image transform.
type Transform struct {
	Width   int
	Height  int
	Resize  string // "cover" (default), "contain", "fill"
	Quality int    // 20 to 100, JPEG only
	Format  string // only "origin" is supported by kilerstack
}

func (t *Transform) values() url.Values {
	q := url.Values{}
	if t == nil {
		return q
	}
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
	return q
}

func (t *Transform) set() bool { return t != nil && len(t.values()) > 0 }

// Download returns the bytes of an object. Pass a Transform to get a resized image.
func (f *FileAPI) Download(ctx context.Context, path string, t *Transform) ([]byte, error) {
	var buf bytes.Buffer
	if err := f.DownloadTo(ctx, path, t, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// DownloadTo copies an object to w.
func (f *FileAPI) DownloadTo(ctx context.Context, path string, t *Transform, w io.Writer) error {
	u := f.objectURL(path)
	if t.set() {
		u = f.s.base() + "/render/image/authenticated/" + url.PathEscape(f.bucket) + "/" + escapePath(path) + "?" + t.values().Encode()
	}
	req, err := f.s.c.newRequest(ctx, http.MethodGet, u, nil, f.s.c.bearer(ctx))
	if err != nil {
		return err
	}
	res, err := f.s.c.do(req, ServiceStorage)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, err = io.Copy(w, res.Body)
	return err
}

// SortBy orders the answer of List.
type SortBy struct {
	Column string `json:"column"` // "name", "created_at", "updated_at", "last_accessed_at"
	Order  string `json:"order"`  // "asc" or "desc"
}

// ListOptions are the options of List.
type ListOptions struct {
	Limit  int // default 100
	Offset int
	SortBy SortBy
	Search string
}

// FileObject is one entry of a listing. Folders have a nil ID.
type FileObject struct {
	Name           string          `json:"name"`
	ID             *string         `json:"id"`
	UpdatedAt      *time.Time      `json:"updated_at"`
	CreatedAt      *time.Time      `json:"created_at"`
	LastAccessedAt *time.Time      `json:"last_accessed_at"`
	Metadata       json.RawMessage `json:"metadata"`
}

// List returns the entries under prefix (a "folder" path; empty for the root).
func (f *FileAPI) List(ctx context.Context, prefix string, o *ListOptions) ([]FileObject, error) {
	if o == nil {
		o = &ListOptions{}
	}
	limit := o.Limit
	if limit == 0 {
		limit = 100
	}
	sb := o.SortBy
	if sb.Column == "" {
		sb.Column = "name"
	}
	if sb.Order == "" {
		sb.Order = "asc"
	}
	body := map[string]any{"prefix": prefix, "limit": limit, "offset": o.Offset, "sortBy": sb}
	if o.Search != "" {
		body["search"] = o.Search
	}
	var out []FileObject
	_, err := f.s.c.doJSON(ctx, ServiceStorage, http.MethodPost, f.s.base()+"/object/list/"+url.PathEscape(f.bucket), f.s.c.bearer(ctx), body, &out, nil)
	return out, err
}

// Remove deletes objects. It returns the ones it deleted.
func (f *FileAPI) Remove(ctx context.Context, paths ...string) ([]FileObject, error) {
	var out []FileObject
	_, err := f.s.c.doJSON(ctx, ServiceStorage, http.MethodDelete, f.s.base()+"/object/"+url.PathEscape(f.bucket), f.s.c.bearer(ctx), map[string]any{"prefixes": paths}, &out, nil)
	return out, err
}

func (f *FileAPI) moveCopy(ctx context.Context, op, from, to, destBucket string) error {
	body := map[string]any{"bucketId": f.bucket, "sourceKey": from, "destinationKey": to}
	if destBucket != "" {
		body["destinationBucket"] = destBucket
	}
	_, err := f.s.c.doJSON(ctx, ServiceStorage, http.MethodPost, f.s.base()+"/object/"+op, f.s.c.bearer(ctx), body, nil, nil)
	return err
}

// Move renames or moves an object. destBucket is optional.
func (f *FileAPI) Move(ctx context.Context, from, to, destBucket string) error {
	return f.moveCopy(ctx, "move", from, to, destBucket)
}

// Copy copies an object. destBucket is optional.
func (f *FileAPI) Copy(ctx context.Context, from, to, destBucket string) error {
	return f.moveCopy(ctx, "copy", from, to, destBucket)
}

// FileInfo describes one object.
type FileInfo struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Version      string          `json:"version"`
	BucketID     string          `json:"bucket_id"`
	Size         int64           `json:"size"`
	ContentType  string          `json:"content_type"`
	CacheControl string          `json:"cache_control"`
	ETag         string          `json:"etag"`
	CreatedAt    *time.Time      `json:"created_at"`
	UpdatedAt    *time.Time      `json:"updated_at"`
	Metadata     json.RawMessage `json:"metadata"`
}

// Info returns the details of one object.
func (f *FileAPI) Info(ctx context.Context, path string) (*FileInfo, error) {
	var out FileInfo
	_, err := f.s.c.doJSON(ctx, ServiceStorage, http.MethodGet, f.s.base()+"/object/info/"+url.PathEscape(f.bucket)+"/"+escapePath(path), f.s.c.bearer(ctx), nil, &out, nil)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Exists tells whether an object exists. Other errors than "not found" are returned.
func (f *FileAPI) Exists(ctx context.Context, path string) (bool, error) {
	_, err := f.Info(ctx, path)
	if err == nil {
		return true, nil
	}
	var ae *APIError
	if errors.As(err, &ae) && (ae.Status == 404 || ae.Status == 400) {
		return false, nil
	}
	return false, err
}

// SignedURLOptions are the options of CreateSignedURL.
type SignedURLOptions struct {
	// Download makes the browser save the file. Use DownloadAs for a file name.
	Download   bool
	DownloadAs string
	Transform  *Transform
}

func (f *FileAPI) absSigned(rel string) string {
	if strings.HasPrefix(rel, "/") {
		return f.s.base() + rel
	}
	return rel
}

// CreateSignedURL returns a link that works without a key until expiresIn has passed.
func (f *FileAPI) CreateSignedURL(ctx context.Context, path string, expiresIn time.Duration, o *SignedURLOptions) (string, error) {
	body := map[string]any{"expiresIn": int64(expiresIn / time.Second)}
	if o != nil && o.Transform.set() {
		t := o.Transform
		tm := map[string]any{}
		if t.Width > 0 {
			tm["width"] = t.Width
		}
		if t.Height > 0 {
			tm["height"] = t.Height
		}
		if t.Resize != "" {
			tm["resize"] = t.Resize
		}
		if t.Quality > 0 {
			tm["quality"] = t.Quality
		}
		if t.Format != "" {
			tm["format"] = t.Format
		}
		body["transform"] = tm
	}
	var out struct {
		SignedURL string `json:"signedURL"`
	}
	if _, err := f.s.c.doJSON(ctx, ServiceStorage, http.MethodPost, f.s.base()+"/object/sign/"+url.PathEscape(f.bucket)+"/"+escapePath(path), f.s.c.bearer(ctx), body, &out, nil); err != nil {
		return "", err
	}
	u := f.absSigned(out.SignedURL)
	if o != nil && (o.Download || o.DownloadAs != "") {
		u += "&download=" + url.QueryEscape(o.DownloadAs)
	}
	return u, nil
}

// SignedURL is one answer of CreateSignedURLs.
type SignedURL struct {
	Path      string
	SignedURL string // empty when Error is set
	Error     string
}

// CreateSignedURLs signs many paths in one call.
func (f *FileAPI) CreateSignedURLs(ctx context.Context, paths []string, expiresIn time.Duration) ([]SignedURL, error) {
	var out []struct {
		Path      string  `json:"path"`
		SignedURL *string `json:"signedURL"`
		Error     *string `json:"error"`
	}
	body := map[string]any{"expiresIn": int64(expiresIn / time.Second), "paths": paths}
	if _, err := f.s.c.doJSON(ctx, ServiceStorage, http.MethodPost, f.s.base()+"/object/sign/"+url.PathEscape(f.bucket), f.s.c.bearer(ctx), body, &out, nil); err != nil {
		return nil, err
	}
	res := make([]SignedURL, len(out))
	for i, o := range out {
		res[i].Path = o.Path
		if o.SignedURL != nil {
			res[i].SignedURL = f.absSigned(*o.SignedURL)
		}
		if o.Error != nil {
			res[i].Error = *o.Error
		}
	}
	return res, nil
}

// SignedUploadURL is a link plus the token to upload one object without a key.
type SignedUploadURL struct {
	SignedURL string
	Token     string
	Path      string
}

// CreateSignedUploadURL makes a one-time upload link for path. It stays valid for two hours.
func (f *FileAPI) CreateSignedUploadURL(ctx context.Context, path string, upsert bool) (*SignedUploadURL, error) {
	h := http.Header{}
	if upsert {
		h.Set("x-upsert", "true")
	}
	var out struct {
		URL string `json:"url"`
	}
	if _, err := f.s.c.doJSON(ctx, ServiceStorage, http.MethodPost, f.s.base()+"/object/upload/sign/"+url.PathEscape(f.bucket)+"/"+escapePath(path), f.s.c.bearer(ctx), map[string]any{}, &out, h); err != nil {
		return nil, err
	}
	full := f.absSigned(out.URL)
	pu, err := url.Parse(full)
	if err != nil {
		return nil, err
	}
	return &SignedUploadURL{SignedURL: full, Token: pu.Query().Get("token"), Path: path}, nil
}

// UploadToSignedURL uploads an object with a token from CreateSignedUploadURL.
func (f *FileAPI) UploadToSignedURL(ctx context.Context, path, token string, body io.Reader, o *FileOptions) (*UploadResult, error) {
	if o == nil {
		o = &FileOptions{}
	}
	u := f.s.base() + "/object/upload/sign/" + url.PathEscape(f.bucket) + "/" + escapePath(path) + "?token=" + url.QueryEscape(token)
	req, err := f.s.c.newRequest(ctx, http.MethodPut, u, body, f.s.c.key)
	if err != nil {
		return nil, err
	}
	ct := o.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	req.Header.Set("Content-Type", ct)
	if o.CacheControl != "" {
		cc := o.CacheControl
		if _, err := strconv.Atoi(cc); err == nil {
			cc = "max-age=" + cc
		}
		req.Header.Set("Cache-Control", cc)
	}
	res, err := f.s.c.do(req, ServiceStorage)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var out UploadResult
	_ = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out)
	out.Path = path
	out.FullPath = f.bucket + "/" + path
	return &out, nil
}

// PublicURLOptions are the options of PublicURL.
type PublicURLOptions struct {
	Download   bool
	DownloadAs string
	Transform  *Transform
}

// PublicURL returns the address of an object in a public bucket. It makes no request.
func (f *FileAPI) PublicURL(path string, o *PublicURLOptions) string {
	var q url.Values
	var u string
	if o != nil && o.Transform.set() {
		q = o.Transform.values()
		u = f.s.base() + "/render/image/public/" + url.PathEscape(f.bucket) + "/" + escapePath(path)
	} else {
		q = url.Values{}
		u = f.s.base() + "/object/public/" + url.PathEscape(f.bucket) + "/" + escapePath(path)
	}
	if o != nil && (o.Download || o.DownloadAs != "") {
		q.Set("download", o.DownloadAs)
	}
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	return u
}
