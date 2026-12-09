package realtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Limits per tenant. A tenant is one personal project, so they are generous.
const (
	maxConcurrentUsers = 500
	maxEventsPerSecond = 500
	maxJoinsPerSecond  = 200
	maxChannelsClient  = 100
)

// service holds the state of the Realtime integration in this process.
type service struct {
	mu   sync.Mutex // one runtime/tenant change at a time
	http *http.Client

	knownMu  sync.Mutex
	known    map[string]bool      // refs registered in this process
	gone     map[string]bool      // refs deleted in this process: never register them lazily
	attempts map[string]time.Time // last lazy registration attempt per ref
	pruned   bool                 // orphan tenants were removed once in this process
	retired  bool                 // builtin mode: the container was stopped once in this process
}

var svc = &service{
	http:     &http.Client{Timeout: 90 * time.Second},
	known:    map[string]bool{},
	gone:     map[string]bool{},
	attempts: map[string]time.Time{},
}

// apiToken signs a short-lived token for the Realtime tenant API.
func apiToken(cfg *config.Config) (string, error) {
	now := time.Now()
	return jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"iss": names.Current().RealtimeIssuer,
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	}).SignedString([]byte(apiSecret(cfg)))
}

// call sends one request to the Realtime API and returns the status code.
// A non-nil out receives the decoded JSON body.
func (s *service) call(ctx context.Context, cfg *config.Config, method, path string, body any, out any) (int, error) {
	tok, err := apiToken(cfg)
	if err != nil {
		return 0, err
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, apiURL(cfg)+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if out != nil && resp.StatusCode < 300 {
		_ = json.Unmarshal(data, out)
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode, fmt.Errorf("realtime api %s %s: %d %s", method, path, resp.StatusCode, truncate(string(data), 300))
	}
	return resp.StatusCode, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// tenantBody is the JSON for PUT /api/tenants/<ref>.
func tenantBody(cfg *config.Config, p *project.Project) map[string]any {
	return map[string]any{
		"tenant": map[string]any{
			"name":                    p.Ref,
			"external_id":             p.Ref,
			"jwt_secret":              p.JWTSecret,
			"max_concurrent_users":    maxConcurrentUsers,
			"max_events_per_second":   maxEventsPerSecond,
			"max_joins_per_second":    maxJoinsPerSecond,
			"max_channels_per_client": maxChannelsClient,
			"extensions": []map[string]any{{
				"type": "postgres_cdc_rls",
				"settings": map[string]any{
					"db_host":               cfg.DBHost(),
					"db_port":               "5432",
					"db_name":               p.DBName,
					"db_user":               "supabase_admin",
					"db_password":           cfg.DBPassword,
					"region":                "us-east-1",
					"poll_interval_ms":      100,
					"poll_max_changes":      500, // per poll; the default 100 caps a burst at ~1000 rows/s
					"poll_max_record_bytes": 1048576,
					// Realtime opens 4 + 4 pooled connections per tenant by default.
					// The cluster has max_connections=150 for all projects.
					"subs_pool_size":      1,
					"subcriber_pool_size": 1,
					"publication":         "supabase_realtime",
					"slot_name":           slotName(p.Ref),
					"ssl_enforced":        false,
				},
			}},
		},
	}
}

// ensureTenant starts the runtime if needed and registers (or updates) the
// project as a tenant. PUT is an upsert, so it is safe to call at every start.
func (s *service) ensureTenant(ctx context.Context, m *project.Manager, p *project.Project) error {
	return s.register(ctx, m, p, false)
}

// register is ensureTenant. A lazy call (from a gateway request) refuses a
// project that was deleted in this process, because the project row can outlive
// the delete hook by a few seconds.
func (s *service) register(ctx context.Context, m *project.Manager, p *project.Project, lazy bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.Cfg.RealtimeBuiltin() {
		return s.registerBuiltin(ctx, m, p, lazy)
	}
	s.knownMu.Lock()
	if lazy && s.gone[p.Ref] {
		s.knownMu.Unlock()
		return fmt.Errorf("project %s is being deleted", p.Ref)
	}
	if !lazy {
		delete(s.gone, p.Ref) // an explicit start (create, start, boot) revives a ref
	}
	s.knownMu.Unlock()
	if err := s.ensureRuntime(ctx, m); err != nil {
		return err
	}
	s.pruneOrphans(ctx, m)
	if _, err := s.call(ctx, m.Cfg, http.MethodPut, "/api/tenants/"+p.Ref, applyOverrides(ctx, m, p, tenantBody(m.Cfg, p)), nil); err != nil {
		return err
	}
	s.markKnown(p.Ref, true)
	m.Log.Info("realtime tenant ready", "ref", p.Ref)
	return nil
}

// pruneOrphans deletes tenants whose project no longer exists (a crash between
// the delete hook and the DB drop, or a failed hook). It runs once per process.
// The caller holds s.mu.
func (s *service) pruneOrphans(ctx context.Context, m *project.Manager) {
	s.knownMu.Lock()
	done := s.pruned
	s.pruned = true
	s.knownMu.Unlock()
	if done {
		return
	}
	var list struct {
		Data []struct {
			ExternalID string `json:"external_id"`
		} `json:"data"`
	}
	if _, err := s.call(ctx, m.Cfg, http.MethodGet, "/api/tenants", nil, &list); err != nil {
		m.Log.Warn("realtime: cannot list tenants", "err", err)
		return
	}
	projects, err := m.List(ctx)
	if err != nil {
		return
	}
	live := map[string]bool{}
	for _, p := range projects {
		live[p.Ref] = true
	}
	for _, t := range list.Data {
		if live[t.ExternalID] {
			continue
		}
		m.Log.Warn("realtime: removing orphan tenant", "ref", t.ExternalID)
		_, _ = s.call(ctx, m.Cfg, http.MethodDelete, "/api/tenants/"+t.ExternalID, nil, nil)
		_ = dropSlots(ctx, m, "p_"+t.ExternalID)
	}
}

// dropTenant removes the tenant and its replication slots. A slot that stays
// behind blocks DROP DATABASE (and an inactive one holds WAL), so slots always
// go. With fence the database also stops accepting connections first: a client
// that is still online makes Realtime reconnect, and the reconnect would create
// the slot again. Use fence only when the database is about to be dropped.
func (s *service) dropTenant(ctx context.Context, m *project.Manager, p *project.Project, fence bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.Cfg.RealtimeBuiltin() {
		return s.dropBuiltin(ctx, m, p, fence)
	}
	s.markKnown(p.Ref, false)
	if fence {
		s.knownMu.Lock()
		s.gone[p.Ref] = true
		s.knownMu.Unlock()
	}
	var errs []error
	if info, err := m.Docker.Inspect(ctx, containerName(m.Cfg)); err == nil && info != nil && info.Running {
		status, err := s.call(ctx, m.Cfg, http.MethodDelete, "/api/tenants/"+p.Ref, nil, nil)
		if err != nil && status != http.StatusNotFound {
			errs = append(errs, err)
		}
	}
	if fence {
		if err := fenceDatabase(ctx, m, p.DBName); err != nil {
			errs = append(errs, err)
		}
	}
	if err := dropSlots(ctx, m, p.DBName); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return fmt.Errorf("%v", errs)
	}
	m.Log.Info("realtime tenant removed", "ref", p.Ref)
	return nil
}

// fenceDatabase stops new connections to a database and ends the current ones.
func fenceDatabase(ctx context.Context, m *project.Manager, db string) error {
	conn, err := m.AdminConn(ctx, "template1")
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, "alter database "+pg.QuoteIdent(db)+" with allow_connections false"); err != nil {
		return err
	}
	_, err = conn.Exec(ctx, `select pg_terminate_backend(pid) from pg_stat_activity
		where datname = $1 and pid <> pg_backend_pid()`, db)
	return err
}

// dropSlots drops every replication slot that belongs to a database. It ends
// the session that holds a slot first and repeats until none is left.
func dropSlots(ctx context.Context, m *project.Manager, db string) error {
	conn, err := m.AdminConn(ctx, "template1")
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	deadline := time.Now().Add(15 * time.Second)
	for {
		rows, err := conn.Query(ctx, `select slot_name from pg_replication_slots where database = $1`, db)
		if err != nil {
			return err
		}
		var slots []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			slots = append(slots, n)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(slots) == 0 {
			return nil
		}
		var last error
		for _, slot := range slots {
			if _, err := conn.Exec(ctx, `select pg_terminate_backend(active_pid) from pg_replication_slots
				where slot_name = $1 and active_pid is not null`, slot); err != nil {
				return err
			}
			// "slot is active" is normal while the walsender exits: try again.
			if _, err := conn.Exec(ctx, `select pg_drop_replication_slot($1)`, slot); err != nil {
				last = fmt.Errorf("drop slot %s: %w", slot, err)
			}
		}
		if time.Now().After(deadline) {
			if last == nil {
				last = fmt.Errorf("slots of %s keep coming back", db)
			}
			return last
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (s *service) markKnown(ref string, v bool) {
	s.knownMu.Lock()
	defer s.knownMu.Unlock()
	if v {
		s.known[ref] = true
	} else {
		delete(s.known, ref)
	}
}

func (s *service) isKnown(ref string) bool {
	s.knownMu.Lock()
	defer s.knownMu.Unlock()
	return s.known[ref]
}

// ensureKnown registers a tenant that this process has not seen yet. A failed
// start hook (Realtime was down) heals on the first request. Attempts are at
// least 10 s apart per project.
func (s *service) ensureKnown(ctx context.Context, m *project.Manager, p *project.Project) error {
	if s.isKnown(p.Ref) {
		return nil
	}
	s.knownMu.Lock()
	last := s.attempts[p.Ref]
	if time.Since(last) < 10*time.Second {
		s.knownMu.Unlock()
		return fmt.Errorf("realtime tenant is not ready")
	}
	s.attempts[p.Ref] = time.Now()
	s.knownMu.Unlock()
	// The gateway's project may be 2 s old. Read it again: register only a
	// project that exists and runs.
	fresh, err := m.Get(ctx, p.Ref)
	if err != nil {
		return err
	}
	if fresh.Status != project.StatusRunning {
		return fmt.Errorf("project %s is %s", p.Ref, fresh.Status)
	}
	return s.register(ctx, m, fresh, true)
}
