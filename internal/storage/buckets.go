package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/project"
)

// Bucket is one row of storage.buckets.
type Bucket struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Owner            *string    `json:"owner"`
	OwnerID          *string    `json:"owner_id"`
	Public           bool       `json:"public"`
	FileSizeLimit    *int64     `json:"file_size_limit"`
	AllowedMimeTypes []string   `json:"allowed_mime_types"`
	CreatedAt        *time.Time `json:"created_at"`
	UpdatedAt        *time.Time `json:"updated_at"`
}

const bucketCols = `id, name, owner::text, owner_id, coalesce(public, false), file_size_limit, allowed_mime_types, created_at, updated_at`

func scanBucket(row pgx.Row) (*Bucket, error) {
	var b Bucket
	err := row.Scan(&b.ID, &b.Name, &b.Owner, &b.OwnerID, &b.Public, &b.FileSizeLimit, &b.AllowedMimeTypes, &b.CreatedAt, &b.UpdatedAt)
	return &b, err
}

// BucketSpec describes a bucket to create.
type BucketSpec struct {
	ID               string
	Name             string
	Public           bool
	FileSizeLimit    *int64
	AllowedMimeTypes []string
}

// BucketListOptions filters ListBuckets.
type BucketListOptions struct {
	Limit      int
	Offset     int
	Search     string
	SortColumn string // id, name, created_at, updated_at
	SortOrder  string // asc, desc
}

// ListBuckets returns the buckets the actor may see (RLS on storage.buckets).
func (s *Service) ListBuckets(ctx context.Context, p *project.Project, a *Actor, o BucketListOptions) ([]Bucket, error) {
	col := map[string]string{"id": "id", "name": "name", "created_at": "created_at", "updated_at": "updated_at"}[o.SortColumn]
	if col == "" {
		col = "name"
	}
	dir := "asc"
	if strings.EqualFold(o.SortOrder, "desc") {
		dir = "desc"
	}
	limit := o.Limit
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	out := []Bucket{}
	err := s.withTx(ctx, p, a, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+bucketCols+` from storage.buckets
			where ($1 = '' or name ilike $1 || '%')
			order by `+col+` `+dir+`, id limit $2 offset $3`, escapeLike(o.Search), limit, max(o.Offset, 0))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			b, err := scanBucket(rows)
			if err != nil {
				return err
			}
			out = append(out, *b)
		}
		return rows.Err()
	})
	return out, err
}

// GetBucket returns one bucket the actor may see.
func (s *Service) GetBucket(ctx context.Context, p *project.Project, a *Actor, id string) (*Bucket, error) {
	var b *Bucket
	err := s.withTx(ctx, p, a, func(tx pgx.Tx) error {
		var err error
		b, err = scanBucket(tx.QueryRow(ctx, `select `+bucketCols+` from storage.buckets where id = $1`, id))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errBucketNotFound
	}
	return b, err
}

// bucketInfo reads a bucket without RLS. Object operations need its limits
// and its public flag even when the caller may not read storage.buckets.
func (s *Service) bucketInfo(ctx context.Context, p *project.Project, id string) (*Bucket, error) {
	if e := validBucketID(id); e != nil {
		return nil, errBucketNotFound
	}
	var b *Bucket
	err := s.withTx(ctx, p, nil, func(tx pgx.Tx) error {
		var err error
		b, err = scanBucket(tx.QueryRow(ctx, `select `+bucketCols+` from storage.buckets where id = $1`, id))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errBucketNotFound
	}
	return b, err
}

func (s *Service) checkBucketLimit(limit *int64) *apiError {
	if limit != nil {
		if *limit < 0 {
			return badRequest("file_size_limit must not be negative")
		}
		if *limit > s.limit() {
			return newErr(http.StatusUnprocessableEntity, "InvalidRequest",
				fmt.Sprintf("The file_size_limit exceeds the global limit of %d bytes (KILERSTACK_STORAGE_FILE_SIZE_LIMIT)", s.limit()))
		}
	}
	return nil
}

// CreateBucket inserts a bucket as the actor (RLS applies).
func (s *Service) CreateBucket(ctx context.Context, p *project.Project, a *Actor, spec BucketSpec) error {
	if spec.ID == "" {
		spec.ID = spec.Name
	}
	if spec.Name == "" {
		spec.Name = spec.ID
	}
	if e := validBucketID(spec.ID); e != nil {
		return e
	}
	if e := validBucketID(spec.Name); e != nil {
		return e
	}
	if e := s.checkBucketLimit(spec.FileSizeLimit); e != nil {
		return e
	}
	return s.withTx(ctx, p, a, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into storage.buckets (id, name, owner, owner_id, public, file_size_limit, allowed_mime_types)
			values ($1, $2, $3::text::uuid, $3::text, $4, $5, $6)`,
			spec.ID, spec.Name, a.ownerArg(), spec.Public, spec.FileSizeLimit, spec.AllowedMimeTypes)
		return err
	})
}

// BucketPatch lists the fields of a bucket update. A nil RawMessage means
// "leave unchanged"; JSON null clears the limit or the mime list.
type BucketPatch struct {
	Public           *bool
	FileSizeLimit    *int64
	AllowedMimeTypes []string
	SetMimeTypes     bool // true: write AllowedMimeTypes (nil clears)
	SetSizeLimit     bool
}

// UpdateBucket changes a bucket as the actor.
func (s *Service) UpdateBucket(ctx context.Context, p *project.Project, a *Actor, id string, patch BucketPatch) error {
	if e := validBucketID(id); e != nil {
		return errBucketNotFound
	}
	var sets []string
	var args []any
	args = append(args, id)
	add := func(col string, v any) {
		args = append(args, v)
		sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
	}
	if patch.Public != nil {
		add("public", *patch.Public)
	}
	if patch.SetSizeLimit {
		if e := s.checkBucketLimit(patch.FileSizeLimit); e != nil {
			return e
		}
		add("file_size_limit", patch.FileSizeLimit)
	}
	if patch.SetMimeTypes {
		add("allowed_mime_types", patch.AllowedMimeTypes)
	}
	if len(sets) == 0 {
		return badRequest("Nothing to update")
	}
	return s.withTx(ctx, p, a, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update storage.buckets set `+strings.Join(sets, ", ")+` where id = $1`, args...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errBucketNotFound
		}
		return nil
	})
}

// DeleteBucket removes an empty bucket as the actor.
func (s *Service) DeleteBucket(ctx context.Context, p *project.Project, a *Actor, id string) error {
	if e := validBucketID(id); e != nil {
		return errBucketNotFound
	}
	if _, err := s.GetBucket(ctx, p, a, id); err != nil {
		return err
	}
	err := s.withTx(ctx, p, a, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `delete from storage.buckets where id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errBucketNotFound
		}
		return nil
	})
	if err != nil {
		var ae *apiError
		if !errors.As(err, &ae) && toAPIError(err).Status == http.StatusConflict {
			return newErr(http.StatusConflict, "Conflict", "The bucket you tried to delete is not empty")
		}
		return err
	}
	if dir, err := s.bucketDir(p.Ref, id); err == nil {
		_ = removeEmptyDir(dir)
	}
	return nil
}

// EmptyBucket deletes every object of a bucket as the actor (RLS applies).
func (s *Service) EmptyBucket(ctx context.Context, p *project.Project, a *Actor, id string) error {
	if e := validBucketID(id); e != nil {
		return errBucketNotFound
	}
	if _, err := s.GetBucket(ctx, p, a, id); err != nil {
		return err
	}
	for {
		var gone []string
		err := s.withTx(ctx, p, a, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `delete from storage.objects
				where id in (select id from storage.objects where bucket_id = $1 limit 500)
				returning version`, id)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var v *string
				if err := rows.Scan(&v); err != nil {
					return err
				}
				if v != nil {
					gone = append(gone, *v)
				}
			}
			return rows.Err()
		})
		if err != nil {
			return err
		}
		for i := range gone {
			s.removeVersion(p.Ref, id, &gone[i])
		}
		if len(gone) == 0 {
			// Rows without a version leave no file; check whether rows remain.
			var left bool
			if err := s.withTx(ctx, p, nil, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, `select exists(select 1 from storage.objects where bucket_id = $1)`, id).Scan(&left)
			}); err != nil {
				return err
			}
			if !left {
				return nil
			}
			return newErr(http.StatusForbidden, "Unauthorized", "Some objects cannot be deleted with this role")
		}
	}
}

// BucketStats counts objects and bytes per bucket (panel).
type BucketStats struct {
	Objects int64 `json:"objects"`
	Bytes   int64 `json:"bytes"`
}

// Stats returns object count and total size per bucket id. No RLS.
func (s *Service) Stats(ctx context.Context, p *project.Project) (map[string]BucketStats, error) {
	out := map[string]BucketStats{}
	err := s.withTx(ctx, p, nil, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select bucket_id, count(*),
			coalesce(sum(case when metadata->>'size' ~ '^[0-9]+$' then (metadata->>'size')::bigint end), 0)
			from storage.objects group by bucket_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var st BucketStats
			if err := rows.Scan(&id, &st.Objects, &st.Bytes); err != nil {
				return err
			}
			out[id] = st
		}
		return rows.Err()
	})
	return out, err
}

// decodeBucketPatch reads a PUT /bucket/{id} body.
func decodeBucketPatch(raw map[string]json.RawMessage) (BucketPatch, error) {
	var patch BucketPatch
	if v, ok := raw["public"]; ok {
		var b bool
		if err := json.Unmarshal(v, &b); err != nil {
			return patch, badRequest("public must be a boolean")
		}
		patch.Public = &b
	}
	if v, ok := raw["file_size_limit"]; ok {
		patch.SetSizeLimit = true
		lim, err := decodeSizeLimit(v)
		if err != nil {
			return patch, err
		}
		patch.FileSizeLimit = lim
	}
	if v, ok := raw["allowed_mime_types"]; ok {
		patch.SetMimeTypes = true
		if string(v) != "null" {
			if err := json.Unmarshal(v, &patch.AllowedMimeTypes); err != nil {
				return patch, badRequest("allowed_mime_types must be an array of strings")
			}
		}
	}
	return patch, nil
}

// decodeSizeLimit reads a number, a size string ("1MB") or null.
func decodeSizeLimit(v json.RawMessage) (*int64, error) {
	if len(v) == 0 || string(v) == "null" {
		return nil, nil
	}
	var n int64
	if err := json.Unmarshal(v, &n); err == nil {
		return &n, nil
	}
	var f float64
	if err := json.Unmarshal(v, &f); err == nil {
		n = int64(f)
		return &n, nil
	}
	var str string
	if err := json.Unmarshal(v, &str); err == nil {
		if strings.TrimSpace(str) == "" {
			return nil, nil
		}
		n, err := parseSize(str)
		if err != nil {
			return nil, badRequest("file_size_limit: " + err.Error())
		}
		return &n, nil
	}
	return nil, badRequest("file_size_limit must be a number or a size such as \"1MB\"")
}

// escapeLike escapes \ % _ for LIKE with the default escape character.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
