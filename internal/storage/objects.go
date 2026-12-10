package storage

import (
	"context"
	"crypto/md5" //nolint:gosec // ETag only, as S3 does
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/project"
)

// Object is one row of storage.objects.
type Object struct {
	ID             string          `json:"id"`
	BucketID       string          `json:"bucket_id"`
	Name           string          `json:"name"`
	Owner          *string         `json:"owner"`
	OwnerID        *string         `json:"owner_id"`
	CreatedAt      *time.Time      `json:"created_at"`
	UpdatedAt      *time.Time      `json:"updated_at"`
	LastAccessedAt *time.Time      `json:"last_accessed_at"`
	Metadata       json.RawMessage `json:"metadata"`
	Version        *string         `json:"version,omitempty"`
	UserMetadata   json.RawMessage `json:"user_metadata,omitempty"`
}

const objectCols = `id::text, bucket_id, name, owner::text, owner_id, created_at, updated_at, last_accessed_at, metadata, version, user_metadata`

func scanObject(row pgx.Row) (*Object, error) {
	var o Object
	var meta, user []byte
	err := row.Scan(&o.ID, &o.BucketID, &o.Name, &o.Owner, &o.OwnerID, &o.CreatedAt, &o.UpdatedAt, &o.LastAccessedAt, &meta, &o.Version, &user)
	if err != nil {
		return nil, err
	}
	o.Metadata, o.UserMetadata = meta, user
	return &o, nil
}

// objMeta is the part of metadata the download path needs.
type objMeta struct {
	ETag         string `json:"eTag"`
	Size         int64  `json:"size"`
	Mimetype     string `json:"mimetype"`
	CacheControl string `json:"cacheControl"`
}

func (o *Object) meta() objMeta {
	var m objMeta
	_ = json.Unmarshal(o.Metadata, &m)
	return m
}

// ---- upload ----

// UploadOptions describes one upload.
type UploadOptions struct {
	Upsert       bool
	ContentType  string
	CacheControl string
	UserMetadata json.RawMessage
	// Size is the declared size in bytes, or -1 when unknown. It only
	// rejects an oversize upload early; the stream length decides.
	Size int64
	// OwnerSub is the owner when no actor is given (signed upload URL).
	OwnerSub string
	// tusID is the TUS upload this stores; the quota check leaves it out.
	tusID string
}

func insertObjectSQL(upsert bool) string {
	q := `insert into storage.objects (id, bucket_id, name, owner, owner_id, metadata, version, user_metadata)
		values ($1::text::uuid, $2, $3, $4::text::uuid, $4::text, $5::jsonb, $6, $7::jsonb)`
	if upsert {
		// Needs the SELECT and UPDATE policies too, as on Supabase.
		q += ` on conflict (bucket_id, name) do update set owner = excluded.owner, owner_id = excluded.owner_id,
			metadata = excluded.metadata, version = excluded.version, user_metadata = excluded.user_metadata,
			last_accessed_at = now()
			returning id::text, created_at, updated_at`
	}
	return q
}

func nilIfEmpty(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}

// existingVersion reads the version of the current object row without RLS.
func (s *Service) existingVersion(ctx context.Context, p *project.Project, bucket, name string) (*string, error) {
	var v *string
	err := s.withTx(ctx, p, nil, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `select version from storage.objects where bucket_id = $1 and name = $2`, bucket, name).Scan(&v)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return v, err
}

// effectiveLimit returns the size limit for a bucket (the smaller of the
// bucket limit and the global limit).
func (s *Service) effectiveLimit(b *Bucket) int64 {
	if b.FileSizeLimit != nil && *b.FileSizeLimit > 0 && *b.FileSizeLimit < s.limit() {
		return *b.FileSizeLimit
	}
	return s.limit()
}

// CanUpload tests whether the actor may write the object (INSERT, and
// UPDATE with upsert) without storing anything.
func (s *Service) CanUpload(ctx context.Context, p *project.Project, a *Actor, bucket, name string, upsert bool) error {
	if e := validObjectName(name); e != nil {
		return e
	}
	if _, err := s.bucketInfo(ctx, p, bucket); err != nil {
		return err
	}
	return s.probe(ctx, p, a, func(tx pgx.Tx) error {
		args := []any{newUUID(), bucket, name, a.ownerArg(), `{}`, newUUID(), nil}
		if upsert {
			var id string
			var c, u *time.Time
			return tx.QueryRow(ctx, insertObjectSQL(true), args...).Scan(&id, &c, &u)
		}
		_, err := tx.Exec(ctx, insertObjectSQL(false), args...)
		return err
	})
}

// Upload streams body to disk and records the object. The actor's RLS
// policies decide; a nil actor skips them (signed upload URL, already
// authorized when it was issued).
func (s *Service) Upload(ctx context.Context, p *project.Project, a *Actor, bucket, name string, body io.Reader, o UploadOptions) (*Object, error) {
	if e := validObjectName(name); e != nil {
		return nil, e
	}
	b, err := s.bucketInfo(ctx, p, bucket)
	if err != nil {
		return nil, err
	}
	ct := o.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	if !mimeAllowed(b.AllowedMimeTypes, ct) {
		return nil, newErr(http.StatusUnsupportedMediaType, "invalid_mime_type", fmt.Sprintf("mime type %s is not supported", strings.SplitN(ct, ";", 2)[0]))
	}
	limit := s.effectiveLimit(b)
	if o.Size > limit {
		return nil, errTooLarge
	}
	// Fail fast on missing permission before we read the body.
	if a != nil {
		if err := s.CanUpload(ctx, p, a, bucket, name, o.Upsert); err != nil {
			return nil, err
		}
	}
	var oldVersion *string
	if o.Upsert {
		if oldVersion, err = s.existingVersion(ctx, p, bucket, name); err != nil {
			return nil, err
		}
	}
	replBucket, replName := "", ""
	if o.Upsert {
		replBucket, replName = bucket, name
	}
	// Check the quota before the body (declared size), and again after it.
	if err := s.checkQuota(ctx, p, o.Size, replBucket, replName, o.tusID); err != nil {
		return nil, err
	}

	tmp, err := s.newTemp(p.Ref)
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }() // no-op after a successful rename
	h := md5.New()                            //nolint:gosec // ETag
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(body, limit+1))
	if err == nil && n > limit {
		err = errTooLarge
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			return nil, err
		}
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, errTooLarge
		}
		return nil, fmt.Errorf("storage: write upload: %w", err)
	}

	if o.Size < 0 {
		if err := s.checkQuota(ctx, p, n, replBucket, replName, o.tusID); err != nil {
			return nil, err
		}
	}

	cc := o.CacheControl
	if cc == "" {
		cc = "max-age=3600"
	}
	now := time.Now().UTC()
	meta, _ := json.Marshal(map[string]any{
		"eTag":           `"` + hex.EncodeToString(h.Sum(nil)) + `"`,
		"size":           n,
		"mimetype":       ct,
		"cacheControl":   cc,
		"lastModified":   now.Format(time.RFC3339Nano),
		"contentLength":  n,
		"httpStatusCode": 200,
	})
	version := newUUID()
	final, err := s.place(tmpPath, p.Ref, bucket, version)
	if err != nil {
		return nil, fmt.Errorf("storage: place file: %w", err)
	}
	owner := any(nil)
	if a != nil {
		owner = a.ownerArg()
	} else if uuidRe.MatchString(o.OwnerSub) {
		owner = o.OwnerSub
	}
	obj := &Object{ID: newUUID(), BucketID: bucket, Name: name, Metadata: meta, Version: &version, CreatedAt: &now, UpdatedAt: &now}
	err = s.withTx(ctx, p, a, func(tx pgx.Tx) error {
		args := []any{obj.ID, bucket, name, owner, string(meta), version, nilIfEmpty(o.UserMetadata)}
		if o.Upsert {
			return tx.QueryRow(ctx, insertObjectSQL(true), args...).Scan(&obj.ID, &obj.CreatedAt, &obj.UpdatedAt)
		}
		_, err := tx.Exec(ctx, insertObjectSQL(false), args...)
		return err
	})
	if err != nil {
		_ = os.Remove(final)
		return nil, err
	}
	if oldVersion != nil && *oldVersion != version {
		s.removeVersion(p.Ref, bucket, oldVersion)
	}
	return obj, nil
}

// ---- read ----

// FindObject returns an object row. With an actor, RLS decides what is
// visible; a hidden object looks like a missing one.
func (s *Service) FindObject(ctx context.Context, p *project.Project, a *Actor, bucket, name string) (*Object, error) {
	if validBucketID(bucket) != nil || validObjectName(name) != nil {
		return nil, errObjectNotFound
	}
	var obj *Object
	err := s.withTx(ctx, p, a, func(tx pgx.Tx) error {
		var err error
		obj, err = scanObject(tx.QueryRow(ctx, `select `+objectCols+` from storage.objects where bucket_id = $1 and name = $2`, bucket, name))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errObjectNotFound
	}
	return obj, err
}

// OpenObject finds an object and opens its file. The caller closes the file.
func (s *Service) OpenObject(ctx context.Context, p *project.Project, a *Actor, bucket, name string) (*Object, *os.File, error) {
	obj, err := s.FindObject(ctx, p, a, bucket, name)
	if err != nil {
		return nil, nil, err
	}
	f, err := s.openFile(p.Ref, obj)
	if err != nil {
		return nil, nil, err
	}
	return obj, f, nil
}

func (s *Service) openFile(ref string, obj *Object) (*os.File, error) {
	if obj.Version == nil {
		return nil, errObjectNotFound
	}
	path, err := s.filePath(ref, obj.BucketID, *obj.Version)
	if err != nil {
		return nil, errObjectNotFound
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.app.Log.Warn("storage: object row without file", "ref", ref, "bucket", obj.BucketID, "name", obj.Name)
			return nil, errObjectNotFound
		}
		return nil, err
	}
	return f, nil
}

// IsPublicBucket reports whether a bucket exists and is public.
func (s *Service) IsPublicBucket(ctx context.Context, p *project.Project, bucket string) (bool, error) {
	b, err := s.bucketInfo(ctx, p, bucket)
	if err != nil {
		return false, err
	}
	return b.Public, nil
}

// Entry is one item of a listing: a file (ID set) or a folder (ID empty).
type Entry struct {
	Name           string          `json:"name"`
	ID             *string         `json:"id"`
	UpdatedAt      *time.Time      `json:"updated_at"`
	CreatedAt      *time.Time      `json:"created_at"`
	LastAccessedAt *time.Time      `json:"last_accessed_at"`
	Metadata       json.RawMessage `json:"metadata"`
}

// ListOptions follows the body of POST /object/list/{bucket}.
type ListOptions struct {
	Prefix     string
	Limit      int
	Offset     int
	Search     string
	SortColumn string // name, id, updated_at, created_at, last_accessed_at
	SortOrder  string // asc, desc
}

// List returns the files and folders directly below a prefix. RLS on
// storage.objects decides what the actor sees.
func (s *Service) List(ctx context.Context, p *project.Project, a *Actor, bucket string, o ListOptions) ([]Entry, error) {
	if validBucketID(bucket) != nil {
		return []Entry{}, nil
	}
	prefix := strings.TrimLeft(o.Prefix, "/")
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	level := strings.Count(prefix, "/") + 1
	col := map[string]string{"name": "name", "id": "id", "updated_at": "updated_at", "created_at": "created_at", "last_accessed_at": "last_accessed_at"}[o.SortColumn]
	if col == "" {
		col = "name"
	}
	dir := "asc"
	if strings.EqualFold(o.SortOrder, "desc") {
		dir = "desc"
	}
	limit := o.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	like := escapeLike(prefix) + "%"
	search := escapeLike(o.Search) + "%"
	// Folders (k = 0) come first, then files. Level counts path segments.
	q := `select name, id, updated_at, created_at, last_accessed_at, metadata from (
		select path_tokens[$3] as name, null::text as id, null::timestamptz as updated_at, null::timestamptz as created_at,
		       null::timestamptz as last_accessed_at, null::jsonb as metadata, 0 as k
		  from storage.objects
		 where bucket_id = $1 and name like $2 and array_length(path_tokens, 1) > $3 and path_tokens[$3] ilike $4
		 group by path_tokens[$3]
		union all
		select path_tokens[$3], id::text, updated_at, created_at, last_accessed_at, metadata, 1
		  from storage.objects
		 where bucket_id = $1 and name like $2 and array_length(path_tokens, 1) = $3 and path_tokens[$3] ilike $4
	) t order by k, ` + col + ` ` + dir + ` nulls last, name limit $5 offset $6`
	out := []Entry{}
	err := s.withTx(ctx, p, a, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, q, bucket, like, level, search, limit, max(o.Offset, 0))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e Entry
			var meta []byte
			if err := rows.Scan(&e.Name, &e.ID, &e.UpdatedAt, &e.CreatedAt, &e.LastAccessedAt, &meta); err != nil {
				return err
			}
			e.Metadata = meta
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}

// ---- delete ----

// Remove deletes objects by name as the actor and returns the deleted rows.
// Names the actor may not delete are skipped, as on Supabase.
func (s *Service) Remove(ctx context.Context, p *project.Project, a *Actor, bucket string, names []string) ([]Object, error) {
	out := []Object{}
	if validBucketID(bucket) != nil || len(names) == 0 {
		return out, nil
	}
	var valid []string
	for _, n := range names {
		if validObjectName(n) == nil {
			valid = append(valid, n)
		}
	}
	if len(valid) == 0 {
		return out, nil
	}
	err := s.withTx(ctx, p, a, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `delete from storage.objects where bucket_id = $1 and name = any($2) returning `+objectCols, bucket, valid)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			o, err := scanObject(rows)
			if err != nil {
				return err
			}
			out = append(out, *o)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		s.removeVersion(p.Ref, bucket, out[i].Version)
	}
	return out, nil
}

// ---- move and copy ----

// Move renames an object, also across buckets. It needs UPDATE (and SELECT)
// policies for the actor.
func (s *Service) Move(ctx context.Context, p *project.Project, a *Actor, srcBucket, srcName, dstBucket, dstName string) error {
	if validBucketID(srcBucket) != nil {
		return errBucketNotFound
	}
	if e := validObjectName(srcName); e != nil {
		return e
	}
	if e := validObjectName(dstName); e != nil {
		return e
	}
	if _, err := s.bucketInfo(ctx, p, dstBucket); err != nil {
		return err
	}
	var from, to string
	moved := false
	err := s.withTx(ctx, p, a, func(tx pgx.Tx) error {
		var version *string
		err := tx.QueryRow(ctx, `update storage.objects set bucket_id = $3, name = $4
			where bucket_id = $1 and name = $2 returning version`, srcBucket, srcName, dstBucket, dstName).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) {
			return errObjectNotFound
		}
		if err != nil {
			return err
		}
		if srcBucket != dstBucket && version != nil {
			if from, err = s.filePath(p.Ref, srcBucket, *version); err != nil {
				return err
			}
			if to, err = s.filePath(p.Ref, dstBucket, *version); err != nil {
				return err
			}
			if err := os.MkdirAll(dirOf(to), 0o700); err != nil {
				return err
			}
			if err := os.Rename(from, to); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			moved = true
		}
		return nil
	})
	if err != nil && moved {
		_ = os.Rename(to, from) // the commit failed: put the file back
	}
	return err
}

// Copy duplicates an object. It needs SELECT on the source and INSERT on the
// destination.
func (s *Service) Copy(ctx context.Context, p *project.Project, a *Actor, srcBucket, srcName, dstBucket, dstName string, upsert bool) (*Object, error) {
	if e := validObjectName(srcName); e != nil {
		return nil, e
	}
	if e := validObjectName(dstName); e != nil {
		return nil, e
	}
	src, err := s.FindObject(ctx, p, a, srcBucket, srcName)
	if err != nil {
		return nil, err
	}
	db, err := s.bucketInfo(ctx, p, dstBucket)
	if err != nil {
		return nil, err
	}
	m := src.meta()
	if !mimeAllowed(db.AllowedMimeTypes, m.Mimetype) {
		return nil, newErr(http.StatusUnsupportedMediaType, "invalid_mime_type", "mime type "+m.Mimetype+" is not supported")
	}
	if m.Size > s.effectiveLimit(db) {
		return nil, errTooLarge
	}
	if src.Version == nil {
		return nil, errObjectNotFound
	}
	srcPath, err := s.filePath(p.Ref, srcBucket, *src.Version)
	if err != nil {
		return nil, errObjectNotFound
	}
	replBucket, replName := "", ""
	if upsert {
		replBucket, replName = dstBucket, dstName
	}
	if err := s.checkQuota(ctx, p, m.Size, replBucket, replName, ""); err != nil {
		return nil, err
	}
	var oldVersion *string
	if upsert {
		if oldVersion, err = s.existingVersion(ctx, p, dstBucket, dstName); err != nil {
			return nil, err
		}
	}
	version := newUUID()
	dstPath, err := s.filePath(p.Ref, dstBucket, version)
	if err != nil {
		return nil, err
	}
	if err := s.linkOrCopy(srcPath, dstPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errObjectNotFound
		}
		return nil, err
	}
	now := time.Now().UTC()
	obj := &Object{ID: newUUID(), BucketID: dstBucket, Name: dstName, Metadata: src.Metadata, Version: &version, CreatedAt: &now, UpdatedAt: &now}
	err = s.withTx(ctx, p, a, func(tx pgx.Tx) error {
		args := []any{obj.ID, dstBucket, dstName, a.ownerArg(), string(src.Metadata), version, nilIfEmpty(src.UserMetadata)}
		if upsert {
			return tx.QueryRow(ctx, insertObjectSQL(true), args...).Scan(&obj.ID, &obj.CreatedAt, &obj.UpdatedAt)
		}
		_, err := tx.Exec(ctx, insertObjectSQL(false), args...)
		return err
	})
	if err != nil {
		_ = os.Remove(dstPath)
		return nil, err
	}
	if oldVersion != nil && *oldVersion != version {
		s.removeVersion(p.Ref, dstBucket, oldVersion)
	}
	return obj, nil
}

// VisibleNames returns the subset of names the actor can see (RLS).
func (s *Service) VisibleNames(ctx context.Context, p *project.Project, a *Actor, bucket string, names []string) (map[string]bool, error) {
	out := map[string]bool{}
	if validBucketID(bucket) != nil || len(names) == 0 {
		return out, nil
	}
	err := s.withTx(ctx, p, a, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select name from storage.objects where bucket_id = $1 and name = any($2)`, bucket, names)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			out[n] = true
		}
		return rows.Err()
	})
	return out, err
}
