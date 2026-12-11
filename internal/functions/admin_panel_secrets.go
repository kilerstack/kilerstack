package functions

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"net/http"
	"sort"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/dbschema"
)

//go:embed sql/0350_functions_secret_times.sql
var secretTimesSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0350_functions_secret_times", Target: dbschema.Meta, SQL: secretTimesSQL})
}

// touchSecretTimes records when secrets were set or removed. A failure only
// costs the "updated" column, so it is logged and not returned.
func (s *Service) touchSecretTimes(ctx context.Context, ref string, set map[string]string, del []string) {
	ctx = context.WithoutCancel(ctx)
	for name := range set {
		if _, err := s.m.Meta.Exec(ctx, `insert into functions_secret_times(ref, name) values($1,$2)
			on conflict (ref, name) do update set updated_at = now()`, ref, name); err != nil {
			s.m.Log.Warn("functions: secret time", "err", err)
		}
	}
	for _, name := range del {
		if _, err := s.m.Meta.Exec(ctx, `delete from functions_secret_times where ref=$1 and name=$2`, ref, name); err != nil {
			s.m.Log.Warn("functions: secret time", "err", err)
		}
	}
}

// SecretMeta describes one secret without its value.
type SecretMeta struct {
	Name      string     `json:"name"`
	Digest    string     `json:"digest"` // first 12 hex digits of SHA-256(value)
	UpdatedAt *time.Time `json:"updated_at"`
	// Functions lists the functions that see the secret; empty: every function that is not isolated.
	Functions []string `json:"functions,omitempty"`
}

// DefaultSecret is a variable every function gets from kilerstack.
type DefaultSecret struct {
	Name string `json:"name"`
	Desc string `json:"desc"`
}

// DefaultSecrets lists the variables that kilerstack sets for every function.
func DefaultSecrets() []DefaultSecret {
	return []DefaultSecret{
		{"SUPABASE_URL", "API URL of this project, reachable from inside the functions runtime."},
		{"SUPABASE_ANON_KEY", "The anon key of this project."},
		{"SUPABASE_SERVICE_ROLE_KEY", "The service_role key. It bypasses RLS: keep it on the server. Not given to isolated functions."},
		{"SUPABASE_DB_URL", "Postgres connection string of this project. Not given to isolated functions."},
	}
}

// GET /api/admin/projects/{ref}/functions/secrets/meta
func (s *Service) apiSecretsMeta(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	secrets, err := s.loadSecrets(r.Context(), p.Ref)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	times := map[string]time.Time{}
	if rows, err := s.m.Meta.Query(r.Context(), `select name, updated_at from functions_secret_times where ref=$1`, p.Ref); err == nil {
		for rows.Next() {
			var n string
			var t time.Time
			if rows.Scan(&n, &t) == nil {
				times[n] = t
			}
		}
		rows.Close()
	}
	out := make([]SecretMeta, 0, len(secrets))
	for _, sc := range secrets {
		k := sc.name
		sum := sha256.Sum256([]byte(sc.value))
		m := SecretMeta{Name: k, Digest: hex.EncodeToString(sum[:])[:12], Functions: sc.functions}
		if t, ok := times[k]; ok {
			t := t
			m.UpdatedAt = &t
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	admin.WriteJSON(w, http.StatusOK, map[string]any{"secrets": out, "defaults": DefaultSecrets()})
}
