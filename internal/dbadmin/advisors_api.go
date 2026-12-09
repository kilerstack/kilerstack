package dbadmin

// Advisors and Query Performance.
//
//	GET  /api/admin/projects/{ref}/advisors?kind=security|performance   findings of the rules
//	GET  /api/admin/projects/{ref}/advisors/query-stats?order=&q=&limit= pg_stat_statements
//	POST /api/admin/projects/{ref}/advisors/query-stats/reset           pg_stat_statements_reset()
//	POST /api/admin/projects/{ref}/advisors/query-stats/enable          create extension pg_stat_statements

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Finding is one result of a rule.
type Finding struct {
	ID          string `json:"id"`
	Rule        string `json:"rule"`
	Level       string `json:"level"`
	Category    string `json:"category"`
	Title       string `json:"title"`
	Entity      string `json:"entity"`
	Detail      string `json:"detail"`
	Description string `json:"description"`
	Remediation string `json:"remediation"`
	FixSQL      string `json:"fix_sql,omitempty"`
}

func init() {
	const b = "/api/admin/projects/{ref}/advisors"
	registerProj("GET "+b, (*api).advisors)
	registerProj("GET "+b+"/query-stats", (*api).queryStats)
	registerProj("POST "+b+"/query-stats/reset", (*api).queryStatsReset)
	registerProj("POST "+b+"/query-stats/enable", (*api).queryStatsEnable)
}

// excludedSchemas lists what the rules skip: schemas that kilerstack or Postgres own.
func excludedSchemas() []string {
	out := []string{"information_schema", "pg_catalog", "pg_toast", "extensions"}
	for s := range systemSchemas {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func levelRank(l string) int {
	switch l {
	case LevelError:
		return 0
	case LevelWarn:
		return 1
	}
	return 2
}

func (x *api) advisors(w http.ResponseWriter, r *http.Request, p *project.Project) {
	kind := strings.ToLower(r.URL.Query().Get("kind"))
	cat := CategorySecurity
	if kind == "performance" {
		cat = CategoryPerformance
	} else {
		kind = "security"
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	excl := excludedSchemas()
	findings := []Finding{}
	var ruleErrs []string
	for _, rule := range advisorRules {
		if rule.Category != cat {
			continue
		}
		rows, err := conn.Query(ctx, rule.SQL, excl)
		if err != nil {
			ruleErrs = append(ruleErrs, rule.Name+": "+err.Error())
			continue
		}
		for rows.Next() {
			var entity, detail string
			var fix *string
			if err := rows.Scan(&entity, &detail, &fix); err != nil {
				ruleErrs = append(ruleErrs, rule.Name+": "+err.Error())
				break
			}
			f := Finding{ID: rule.Name + ":" + entity, Rule: rule.Name, Level: rule.Level, Category: rule.Category, Title: rule.Title,
				Entity: entity, Detail: detail, Description: rule.Description, Remediation: rule.Remediation}
			if fix != nil {
				f.FixSQL = *fix
			}
			findings = append(findings, f)
		}
		rows.Close()
	}
	sort.SliceStable(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if levelRank(a.Level) != levelRank(b.Level) {
			return levelRank(a.Level) < levelRank(b.Level)
		}
		if a.Title != b.Title {
			return a.Title < b.Title
		}
		return a.Entity < b.Entity
	})
	counts := map[string]int{"ERROR": 0, "WARN": 0, "INFO": 0}
	for _, f := range findings {
		counts[f.Level]++
	}
	rules := []map[string]string{}
	for _, rule := range advisorRules {
		if rule.Category == cat {
			rules = append(rules, map[string]string{"name": rule.Name, "title": rule.Title, "level": rule.Level})
		}
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"kind": kind, "findings": findings, "counts": counts, "rules": rules, "errors": ruleErrs,
		"checked_at": time.Now().UTC().Format(time.RFC3339)})
}

// ---- Query Performance ----

// QueryStat is one normalized statement of pg_stat_statements.
type QueryStat struct {
	QueryID  string  `json:"query_id"`
	Query    string  `json:"query"`
	Role     string  `json:"role"`
	Calls    int64   `json:"calls"`
	TotalMS  float64 `json:"total_ms"`
	MeanMS   float64 `json:"mean_ms"`
	MinMS    float64 `json:"min_ms"`
	MaxMS    float64 `json:"max_ms"`
	Rows     int64   `json:"rows"`
	HitRate  float64 `json:"cache_hit"` // percent, -1 when the statement read no blocks
	SharedHi int64   `json:"shared_hit"`
	SharedRd int64   `json:"shared_read"`
}

func (x *api) queryStats(w http.ResponseWriter, r *http.Request, p *project.Project) {
	q := r.URL.Query()
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out := map[string]any{"available": false, "installed": false, "loaded": false, "rows": []QueryStat{}}
	var avail, installed bool
	_ = conn.QueryRow(ctx, `select exists(select 1 from pg_available_extensions where name = 'pg_stat_statements'),
		exists(select 1 from pg_extension where extname = 'pg_stat_statements')`).Scan(&avail, &installed)
	var preload string
	_ = conn.QueryRow(ctx, `show shared_preload_libraries`).Scan(&preload)
	out["available"], out["installed"] = avail, installed
	out["preloaded"] = strings.Contains(preload, "pg_stat_statements")
	if !installed {
		admin.WriteJSON(w, http.StatusOK, out)
		return
	}
	order := map[string]string{"total": "total_exec_time", "calls": "calls", "mean": "mean_exec_time", "max": "max_exec_time", "rows": "rows"}[q.Get("order")]
	if order == "" {
		order = "total_exec_time"
		out["order"] = "total"
	} else {
		out["order"] = q.Get("order")
	}
	args := []any{}
	where := "s.dbid = (select oid from pg_database where datname = current_database())"
	if f := strings.TrimSpace(q.Get("q")); f != "" {
		args = append(args, "%"+strings.ToLower(f)+"%")
		where += " and lower(s.query) like $1"
	}
	if rl := strings.TrimSpace(q.Get("role")); rl != "" {
		args = append(args, rl)
		where += " and r.rolname = $" + string(rune('0'+len(args)))
	}
	rows, err := conn.Query(ctx, `select s.queryid::text, left(s.query, 8000), coalesce(r.rolname::text, ''), s.calls,
			s.total_exec_time, s.mean_exec_time, s.min_exec_time, s.max_exec_time, s.rows,
			s.shared_blks_hit, s.shared_blks_read
		from pg_stat_statements s left join pg_roles r on r.oid = s.userid
		where `+where+` order by `+order+` desc limit 200`, args...)
	if err != nil {
		// Installed, but the library is not loaded: Postgres says so with SQLSTATE 55000.
		out["message"] = err.Error()
		admin.WriteJSON(w, http.StatusOK, out)
		return
	}
	defer rows.Close()
	list := []QueryStat{}
	var totalMS float64
	for rows.Next() {
		var s QueryStat
		if err := rows.Scan(&s.QueryID, &s.Query, &s.Role, &s.Calls, &s.TotalMS, &s.MeanMS, &s.MinMS, &s.MaxMS, &s.Rows, &s.SharedHi, &s.SharedRd); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.HitRate = -1
		if s.SharedHi+s.SharedRd > 0 {
			s.HitRate = float64(s.SharedHi) * 100 / float64(s.SharedHi+s.SharedRd)
		}
		totalMS += s.TotalMS
		list = append(list, s)
	}
	var slow int
	var hit, read, calls, nrows int64
	var allMS float64
	for _, s := range list {
		if s.MeanMS > 100 {
			slow++
		}
		hit += s.SharedHi
		read += s.SharedRd
		calls += s.Calls
		nrows += s.Rows
		allMS += s.TotalMS
	}
	summary := map[string]any{"statements": len(list), "slow": slow, "total_ms": allMS, "cache_hit": -1.0, "rows_per_call": 0.0}
	if hit+read > 0 {
		summary["cache_hit"] = float64(hit) * 100 / float64(hit+read)
	}
	if calls > 0 {
		summary["rows_per_call"] = float64(nrows) / float64(calls)
	}
	out["loaded"], out["rows"], out["summary"], out["total_ms"] = true, list, summary, totalMS
	admin.WriteJSON(w, http.StatusOK, out)
}

func (x *api) queryStatsReset(w http.ResponseWriter, r *http.Request, p *project.Project) {
	if x.runDDL(w, r, p, "select pg_stat_statements_reset()") {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (x *api) queryStatsEnable(w http.ResponseWriter, r *http.Request, p *project.Project) {
	if x.runDDL(w, r, p, "create extension if not exists pg_stat_statements schema extensions") {
		w.WriteHeader(http.StatusNoContent)
	}
}
