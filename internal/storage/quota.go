package storage

// Per-project storage quota. One project must not fill the shared disk.
//
// The limit is KILERSTACK_STORAGE_QUOTA_MB (0 or unset: no limit), or the
// project setting STORAGE_QUOTA_MB in project_env scope "storage" (0: no limit
// for this project). Usage is the sum of metadata.size over storage.objects
// plus the declared length of every open TUS upload. The check runs before a
// write, so two uploads at the same moment can pass it together: the limit is
// a soft one by at most their size.

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0160_storage_env_scope.sql
var envScopeSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0160_storage_env_scope", Target: dbschema.Meta, SQL: envScopeSQL})
}

// QuotaKey is the project_env key (scope storage) of the per-project quota in MB.
const QuotaKey = "STORAGE_QUOTA_MB"

// parseQuotaMB reads a quota in MB. It returns the limit in bytes, 0 for no limit.
func parseQuotaMB(v string) (int64, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 || n > 1<<30 {
		return 0, fmt.Errorf("invalid storage quota %q: use a whole number of MB, 0 for no limit", v)
	}
	return n << 20, nil
}

func globalQuotaFromEnv() int64 {
	n, err := parseQuotaMB(names.Getenv("KILERSTACK_STORAGE_QUOTA_MB"))
	if err != nil {
		return 0
	}
	return n
}

// quota returns the byte limit of a project, 0 for no limit.
func (s *Service) quota(ctx context.Context, p *project.Project) (int64, error) {
	if s.app == nil || s.app.Manager == nil {
		return s.globalQuota, nil
	}
	env, err := s.app.Manager.ProjectEnv(ctx, p.Ref, project.ScopeStorage)
	if err != nil {
		return 0, err
	}
	if v, ok := env[QuotaKey]; ok {
		if n, err := parseQuotaMB(v); err == nil {
			return n, nil
		}
	}
	return s.globalQuota, nil
}

// storedBytes sums the size of every object of a project. With bucket and
// name set, that object is left out (an upsert replaces it).
func (s *Service) storedBytes(ctx context.Context, p *project.Project, bucket, name string) (int64, error) {
	var n int64
	err := s.withTx(ctx, p, nil, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select coalesce(sum(case when metadata->>'size' ~ '^[0-9]+$'
				then (metadata->>'size')::bigint else 0 end), 0)::bigint
			from storage.objects where not (bucket_id = $1 and name = $2)`, bucket, name).Scan(&n)
	})
	return n, err
}

// pendingTusBytes sums the declared length of the open TUS uploads of a
// project, without the upload skipID.
func (s *Service) pendingTusBytes(ref, skipID string) int64 {
	dir, err := s.tusDir(ref)
	if err != nil {
		return 0
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var sum int64
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || id == skipID || !tusIDRe.MatchString(id) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var st tusState
		if json.Unmarshal(b, &st) != nil || time.Since(st.Created) > tusTTL {
			continue
		}
		sum += st.Length
	}
	return sum
}

// errQuota is the answer when an upload would pass the project quota. The
// shape is the one of the other storage errors (supabase-js reads message).
func errQuota(limit int64) *apiError {
	return newErr(http.StatusRequestEntityTooLarge, "Payload too large",
		fmt.Sprintf("The project storage quota of %d MB is exceeded", limit>>20))
}

// checkQuota fails when adding size bytes would pass the project quota.
// replaceBucket/replaceName name an object the write replaces (upsert);
// skipTus is the TUS upload being written, which is counted by size already.
func (s *Service) checkQuota(ctx context.Context, p *project.Project, size int64, replaceBucket, replaceName, skipTus string) error {
	limit, err := s.quota(ctx, p)
	if err != nil || limit <= 0 {
		return err
	}
	used, err := s.storedBytes(ctx, p, replaceBucket, replaceName)
	if err != nil {
		return err
	}
	used += s.pendingTusBytes(p.Ref, skipTus)
	if quotaExceeded(used, size, limit) {
		return errQuota(limit)
	}
	return nil
}

func quotaExceeded(used, size, limit int64) bool {
	return limit > 0 && used+max(size, 0) > limit
}
