// Package storage implements the Supabase Storage API subset that
// supabase-js uses (buckets, objects, signed URLs) on top of the project
// database and the local disk.
//
// Every request that needs authorization runs in one transaction that does
// `set local role <jwt role>` and sets request.jwt.claims, so RLS policies on
// storage.objects and storage.buckets work as they do on Supabase.
//
// Files live in $KILERSTACK_DATA_DIR/storage/<ref>/<bucket>/<version>. The
// version is a random UUID that kilerstack stores in storage.objects.version.
// A client-chosen object name never reaches the file system, so path
// traversal and name collisions (a/b next to a, case-insensitive disks) are
// impossible. Upserts write a new version and delete the old file after the
// commit.
//
// Image transforms are in transform.go, resumable uploads (TUS) in tus.go. Not implemented (answers 501): S3 API.
package storage

import (
	"context"
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/gateway"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0100_storage.sql
var storageSQL string

const (
	apiPrefix = "/storage/v1"
	// DefaultFileSizeLimit is the global upload limit (Supabase default: 50 MB).
	// Override with KILERSTACK_STORAGE_FILE_SIZE_LIMIT (bytes, or 10MB, 1GB).
	DefaultFileSizeLimit int64 = 50 << 20
	// poolSize is the storage share of the per-project connection budget.
	poolSize = 3
)

func init() {
	dbschema.Register(dbschema.Migration{ID: "0100_storage", Target: dbschema.Template, SQL: storageSQL})
	gateway.Register(apiPrefix, func(a *app.App) (gateway.Handler, error) {
		return &handler{svc: Shared(a)}, nil
	}, gateway.SkipAPIKey(skipAPIKey))
	project.OnProjectStart(func(ctx context.Context, m *project.Manager, p *project.Project) error {
		cleanTemp(m.Cfg.DataDir, p.Ref)
		return nil
	})
	project.OnProjectStop(func(_ context.Context, _ *project.Manager, p *project.Project) error {
		closePool(p.Ref)
		return nil
	})
	project.OnProjectDelete(func(_ context.Context, m *project.Manager, p *project.Project) error {
		closePool(p.Ref)
		return os.RemoveAll(filepath.Join(m.Cfg.DataDir, "storage", p.Ref))
	})
}

// Service holds the shared state of the storage feature.
type Service struct {
	app       *app.App
	root      string // <data>/storage
	fileLimit atomic.Int64
	// globalQuota is KILERSTACK_STORAGE_QUOTA_MB in bytes (0: no limit).
	globalQuota int64

	mu    sync.Mutex
	pools map[string]*pgxpool.Pool
}

var (
	sharedOnce sync.Once
	shared     *Service
	sharedMu   sync.Mutex // guards reads of shared from hooks
)

// Shared returns the one Service of this process.
func Shared(a *app.App) *Service {
	sharedOnce.Do(func() {
		limit := DefaultFileSizeLimit
		if v := strings.TrimSpace(names.Getenv("KILERSTACK_STORAGE_FILE_SIZE_LIMIT")); v != "" {
			if n, err := parseSize(v); err == nil && n > 0 {
				limit = n
			}
		}
		s := &Service{
			app:   a,
			root:  filepath.Join(a.Cfg.DataDir, "storage"),
			pools: map[string]*pgxpool.Pool{},

			globalQuota: globalQuotaFromEnv(),
		}
		s.fileLimit.Store(limit)
		sharedMu.Lock()
		shared = s
		sharedMu.Unlock()
	})
	return shared
}

func closePool(ref string) {
	sharedMu.Lock()
	s := shared
	sharedMu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	pool := s.pools[ref]
	delete(s.pools, ref)
	s.mu.Unlock()
	if pool != nil {
		pool.Close()
	}
}

// pool returns the connection pool of a project DB. It connects as
// supabase_storage_admin, the owner of the storage tables.
func (s *Service) pool(ctx context.Context, p *project.Project) (*pgxpool.Pool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pool, ok := s.pools[p.Ref]; ok {
		return pool, nil
	}
	u, err := url.Parse(s.app.Cfg.HostDSN(p.DBName))
	if err != nil {
		return nil, err
	}
	u.User = url.UserPassword("supabase_storage_admin", s.app.Cfg.DBPassword)
	q := u.Query()
	q.Set("application_name", names.Current().StorageAppName)
	u.RawQuery = q.Encode()
	cfg, err := pgxpool.ParseConfig(u.String())
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = poolSize
	cfg.MinConns = 0
	cfg.MaxConnIdleTime = 30 * time.Second
	cfg.ConnConfig.ConnectTimeout = 10 * time.Second
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	s.pools[p.Ref] = pool
	return pool, nil
}

// withTx runs fn in one transaction. With an actor it first switches to the
// actor's role and claims, so RLS applies. Without one it runs as the table
// owner (no RLS): use that only for checks kilerstack itself must make.
func (s *Service) withTx(ctx context.Context, p *project.Project, a *Actor, fn func(tx pgx.Tx) error) error {
	pool, err := s.pool(ctx, p)
	if err != nil {
		return err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if a != nil {
		if err := a.apply(ctx, tx); err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// probe runs fn like withTx but always rolls back. It tests whether a
// statement would pass RLS without keeping its effect.
func (s *Service) probe(ctx context.Context, p *project.Project, a *Actor, fn func(tx pgx.Tx) error) error {
	pool, err := s.pool(ctx, p)
	if err != nil {
		return err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if a != nil {
		if err := a.apply(ctx, tx); err != nil {
			return err
		}
	}
	return fn(tx)
}

// ---- size parsing ----

// parseSize reads "1048576", "10MB", "1.5 GB". Units are powers of 1024.
func parseSize(s string) (int64, error) {
	s = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), " ", ""))
	mult := int64(1)
	for _, u := range []struct {
		suffix string
		mult   int64
	}{{"TB", 1 << 40}, {"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10}, {"B", 1}} {
		if strings.HasSuffix(s, u.suffix) {
			s = strings.TrimSuffix(s, u.suffix)
			mult = u.mult
			break
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return int64(f * float64(mult)), nil
}

// cleanTemp removes stale upload temp files of a project (left by a crash).
func cleanTemp(dataDir, ref string) {
	dir := filepath.Join(dataDir, "storage", ref, tmpDirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err == nil && time.Since(info.ModTime()) > 6*time.Hour {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
