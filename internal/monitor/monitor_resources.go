package monitor

// Two more read-only routes for the panel Home and Settings > Infrastructure:
//
//	GET /api/admin/projects/{ref}/gateway-stats   ?minutes=60   requests, warnings, errors per service (in memory)
//	GET /api/admin/resources                      CPU, memory, disk, connections of the instance (docker stats; about a second)

import (
	"context"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/gateway"
)

func init() {
	reg := func(pattern string, f func(*svc, http.ResponseWriter, *http.Request)) {
		admin.Register(pattern, func(a *app.App) http.Handler {
			s := &svc{a: a}
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f(s, w, r) })
		})
	}
	reg("GET /api/admin/projects/{ref}/gateway-stats", (*svc).gatewayStats)
	reg("GET /api/admin/resources", (*svc).resources)
}

func (s *svc) gatewayStats(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	if _, err := s.a.Manager.Get(r.Context(), ref); err != nil {
		admin.WriteError(w, http.StatusNotFound, "project not found")
		return
	}
	minutes, _ := strconv.Atoi(r.URL.Query().Get("minutes"))
	if minutes < 1 || minutes > gateway.StatWindow {
		minutes = 60
	}
	series := gateway.Stats.Snapshot(ref, minutes)
	var total, failed int64
	for _, x := range series {
		total += x.Total
		failed += x.Warnings + x.Errors
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{
		"minutes": minutes, "services": series, "total": total, "failed": failed,
	})
}

type ctrStat struct {
	Name     string  `json:"name"`
	State    string  `json:"state"`
	CPU      float64 `json:"cpu_percent"`
	MemBytes int64   `json:"mem_bytes"`
	MemLimit int64   `json:"mem_limit"`
}

// containerStats runs one docker stats call for every container of the instance.
func (s *svc) containerStats(ctx context.Context, states map[string]string) ([]ctrStat, error) {
	prefix := s.a.Cfg.Name() + "-"
	var names []string
	for n := range states {
		if strings.HasPrefix(n, prefix) {
			names = append(names, n)
		}
	}
	out := make([]ctrStat, 0, len(names))
	running := []string{}
	for _, n := range names {
		out = append(out, ctrStat{Name: n, State: states[n]})
		if states[n] == "running" {
			running = append(running, n)
		}
	}
	if len(running) > 0 {
		args := append([]string{"stats", "--no-stream", "--format", "{{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}"}, running...)
		b, err := exec.CommandContext(ctx, s.a.Cfg.DockerBin, args...).Output()
		if err != nil { // one retry: docker stats sometimes fails when many run at once on a shared host
			b, err = exec.CommandContext(ctx, s.a.Cfg.DockerBin, args...).Output()
		}
		if err != nil {
			return out, err // the states are still right; CPU and memory stay 0
		}
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Split(strings.TrimSpace(l), "\t")
			if len(f) != 3 {
				continue
			}
			for i := range out {
				if out[i].Name == f[0] {
					out[i].CPU, _ = strconv.ParseFloat(strings.TrimSuffix(f[1], "%"), 64)
					used, limit, _ := strings.Cut(f[2], "/")
					out[i].MemBytes, out[i].MemLimit = memBytes(used), memBytes(limit)
				}
			}
		}
	}
	return out, nil
}

func (s *svc) resources(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	out := map[string]any{"db_container": s.a.Cfg.DBHost()}
	states, err := s.containerStates(ctx)
	if err != nil {
		out["docker"] = map[string]any{"ok": false, "error": err.Error()}
		out["containers"] = []ctrStat{}
	} else {
		out["docker"] = map[string]any{"ok": true}
		cs, err := s.containerStats(ctx, states)
		if err != nil {
			out["stats_error"] = err.Error() // docker answers, but CPU and memory are missing
			s.a.Log.Warn("monitor: docker stats failed", "err", err, "ctx", ctx.Err(), "req", r.Context().Err())
		}
		if cs == nil {
			cs = []ctrStat{}
		}
		out["containers"] = cs
	}
	var free, total uint64
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.a.Cfg.DataDir, &st); err == nil {
		free, total = uint64(st.Bavail)*uint64(st.Bsize), uint64(st.Blocks)*uint64(st.Bsize)
	}
	out["disk"] = map[string]any{"free": free, "total": total}
	used, max := 0, 0
	var dbBytes, walBytes int64
	if conn, err := s.a.Manager.AdminConn(ctx, "template1"); err == nil {
		defer conn.Close(context.WithoutCancel(ctx))
		var mc string
		if conn.QueryRow(ctx, `show max_connections`).Scan(&mc) == nil {
			max, _ = strconv.Atoi(mc)
		}
		_ = conn.QueryRow(ctx, `select count(*) from pg_stat_activity where backend_type = 'client backend'`).Scan(&used)
		_ = conn.QueryRow(ctx, `select coalesce(sum(pg_database_size(datname)), 0)::bigint from pg_database where datname like 'p\_%'`).Scan(&dbBytes)
		_ = conn.QueryRow(ctx, `select coalesce(sum(size), 0)::bigint from pg_ls_waldir()`).Scan(&walBytes)
	}
	out["connections"] = map[string]any{"used": used, "max": max}
	out["db_bytes"], out["wal_bytes"] = dbBytes, walBytes
	admin.WriteJSON(w, http.StatusOK, out)
}
