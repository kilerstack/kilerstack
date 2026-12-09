// Package monitor is the admin API for what the panel shows about the running
// system: memory, database size, connections, container logs, instance facts.
//
//	GET /api/admin/stats                       database sizes, connections, container states
//	GET /api/admin/stats/ram                   memory per container (docker stats; takes about a second)
//	GET /api/admin/projects/{ref}/health       containers, DB size, connections, replication slot lag
//	GET /api/admin/logs                        ?service=auth|rest|db|functions|realtime|kilerstack&ref=&tail=&q=
//	GET /api/admin/instance                    version, images, disk space, URLs
package monitor

import (
	"context"
	"errors"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/logbuf"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
)

func init() {
	reg := func(pattern string, f func(*svc, http.ResponseWriter, *http.Request)) {
		admin.Register(pattern, func(a *app.App) http.Handler {
			s := &svc{a: a}
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f(s, w, r) })
		})
	}
	reg("GET /api/admin/stats", (*svc).stats)
	reg("GET /api/admin/stats/ram", (*svc).ram)
	reg("GET /api/admin/projects/{ref}/health", (*svc).health)
	reg("GET /api/admin/logs", (*svc).logs)
	reg("GET /api/admin/instance", (*svc).instance)
}

type svc struct{ a *app.App }

// containerStates returns name -> state for every container of the instance.
func (s *svc) containerStates(ctx context.Context) (map[string]string, error) {
	out, err := s.a.Manager.Docker.Run(ctx, "ps", "-a", "--filter", "label="+names.Current().Label("instance")+"="+s.a.Cfg.Instance,
		"--format", "{{.Names}}\t{{.State}}")
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if n, st, ok := strings.Cut(strings.TrimSpace(l), "\t"); ok {
			m[n] = st
		}
	}
	// Postgres, realtime and functions carry no instance label in older runs: ask by name too.
	for _, n := range []string{s.a.Cfg.DBHost(), s.a.Cfg.Name("realtime"), s.a.Cfg.Name("functions")} {
		if _, ok := m[n]; ok {
			continue
		}
		if info, err := s.a.Manager.Docker.Inspect(ctx, n); err == nil && info != nil {
			m[n] = info.Status
		}
	}
	return m, nil
}

type projectStats struct {
	DBBytes     int64             `json:"db_bytes"`
	Connections int               `json:"connections"`
	Containers  map[string]string `json:"containers"` // auth, rest -> running, exited, missing ...
}

func (s *svc) stats(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	m := s.a.Manager
	ps, err := m.List(ctx)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := map[string]any{}
	states, derr := s.containerStates(ctx)
	if derr != nil {
		out["docker"] = map[string]any{"ok": false, "error": derr.Error()}
	} else {
		out["docker"] = map[string]any{"ok": true}
	}
	res := map[string]*projectStats{}
	for _, p := range ps {
		ps := &projectStats{Containers: map[string]string{}}
		for _, svc := range []string{"auth", "rest"} {
			if svc == "auth" && p.AuthMode == project.AuthBuiltin {
				ps.Containers[svc] = m.AuthState(p) // GoTrue runs in the kilerstack process
				continue
			}
			if derr == nil {
				st, ok := states[s.a.Cfg.Name(p.Ref, svc)]
				if !ok {
					st = "missing"
				}
				ps.Containers[svc] = st
			}
		}
		res[p.Ref] = ps
	}
	maxConns, used := 0, 0
	conn, err := m.AdminConn(ctx, "template1")
	if err == nil {
		defer conn.Close(context.WithoutCancel(ctx))
		var mc string
		if conn.QueryRow(ctx, `show max_connections`).Scan(&mc) == nil {
			maxConns, _ = strconv.Atoi(mc)
		}
		_ = conn.QueryRow(ctx, `select count(*) from pg_stat_activity where backend_type = 'client backend'`).Scan(&used)
		if rows, err := conn.Query(ctx, `select d.datname, pg_database_size(d.datname),
				(select count(*) from pg_stat_activity a where a.datname = d.datname)
			from pg_database d where d.datname like 'p\_%'`); err == nil {
			for rows.Next() {
				var name string
				var size int64
				var n int
				if rows.Scan(&name, &size, &n) == nil {
					for _, p := range ps {
						if p.DBName == name {
							res[p.Ref].DBBytes, res[p.Ref].Connections = size, n
						}
					}
				}
			}
			rows.Close()
		}
	} else {
		out["db_error"] = err.Error()
	}
	out["projects"] = res
	out["connections"] = map[string]any{"used": used, "max": maxConns}
	admin.WriteJSON(w, http.StatusOK, out)
}

// memBytes parses the first number of a docker MemUsage value, "12.5MiB / 7.6GiB".
func memBytes(s string) int64 {
	s, _, _ = strings.Cut(s, "/")
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && (s[i] == '.' || (s[i] >= '0' && s[i] <= '9')) {
		i++
	}
	f, err := strconv.ParseFloat(s[:i], 64)
	if err != nil {
		return 0
	}
	mult := map[string]float64{"b": 1, "kb": 1e3, "kib": 1 << 10, "mb": 1e6, "mib": 1 << 20, "gb": 1e9, "gib": 1 << 30}
	return int64(f * mult[strings.ToLower(strings.TrimSpace(s[i:]))])
}

// containerMem returns name -> bytes for the running containers of the instance.
func (s *svc) containerMem(ctx context.Context) (map[string]int64, error) {
	// Only the containers of this instance: "docker stats" on every container of a shared host is slow.
	prefix := s.a.Cfg.Name() + "-"
	ls, err := exec.CommandContext(ctx, s.a.Cfg.DockerBin, "ps", "--filter", "name=^"+prefix, "--format", "{{.Names}}").Output()
	if err != nil {
		return nil, err
	}
	names := strings.Fields(string(ls))
	if len(names) == 0 {
		return map[string]int64{}, nil
	}
	args := append([]string{"stats", "--no-stream", "--format", "{{.Name}}\t{{.MemUsage}}"}, names...)
	b, err := exec.CommandContext(ctx, s.a.Cfg.DockerBin, args...).Output()
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, l := range strings.Split(string(b), "\n") {
		n, mem, ok := strings.Cut(strings.TrimSpace(l), "\t")
		if ok && strings.HasPrefix(n, prefix) {
			out[n] = memBytes(mem)
		}
	}
	return out, nil
}

func (s *svc) ram(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	mem, err := s.containerMem(ctx)
	if err != nil {
		admin.WriteError(w, http.StatusServiceUnavailable, "docker is not reachable: "+err.Error())
		return
	}
	ps, err := s.a.Manager.List(ctx)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	per := map[string]int64{}
	var total int64
	for _, p := range ps {
		var n int64
		for _, svc := range []string{"auth", "rest"} {
			n += mem[s.a.Cfg.Name(p.Ref, svc)]
		}
		per[p.Ref] = n
		total += n
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"projects": per, "total": total, "containers": mem})
}

func (s *svc) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	p, err := s.a.Manager.Get(ctx, r.PathValue("ref"))
	if err != nil {
		if errors.Is(err, project.ErrNotFound) {
			admin.WriteError(w, http.StatusNotFound, "project not found")
		} else {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	type ctr struct {
		Service  string `json:"service"`
		Status   string `json:"status"`
		MemBytes int64  `json:"mem_bytes"`
	}
	out := map[string]any{"status": p.Status, "budget": config.PostgRESTPool + config.GoTruePool}
	var cs []ctr
	mem, merr := s.containerMem(ctx)
	for _, svc := range []string{"auth", "rest"} {
		c := ctr{Service: svc, Status: "unknown"}
		if svc == "auth" && p.AuthMode == project.AuthBuiltin {
			c.Status = s.a.Manager.AuthState(p)
			cs = append(cs, c)
			continue
		}
		if info, err := s.a.Manager.Docker.Inspect(ctx, s.a.Cfg.Name(p.Ref, svc)); err == nil {
			c.Status = "missing"
			if info != nil {
				c.Status = info.Status
			}
		}
		if merr == nil {
			c.MemBytes = mem[s.a.Cfg.Name(p.Ref, svc)]
		}
		cs = append(cs, c)
	}
	out["containers"] = cs
	if conn, err := s.a.Manager.AdminConn(ctx, "template1"); err == nil {
		defer conn.Close(context.WithoutCancel(ctx))
		var size int64
		var n int
		_ = conn.QueryRow(ctx, `select coalesce(pg_database_size($1::text), 0)`, p.DBName).Scan(&size)
		_ = conn.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = $1`, p.DBName).Scan(&n)
		out["db_bytes"], out["connections"] = size, n
		var slot struct {
			Name   string `json:"name"`
			Active bool   `json:"active"`
			Lag    int64  `json:"retained_bytes"`
			Wal    string `json:"wal_status"`
		}
		err := conn.QueryRow(ctx, `select slot_name::text, active, coalesce(wal_status, ''),
				coalesce(pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn), 0)::bigint
			from pg_replication_slots where database = $1 and slot_type = 'logical' limit 1`, p.DBName).
			Scan(&slot.Name, &slot.Active, &slot.Wal, &slot.Lag)
		if err == nil {
			out["slot"] = slot
		}
	} else {
		out["db_error"] = err.Error()
	}
	admin.WriteJSON(w, http.StatusOK, out)
}

var logServices = map[string]bool{"auth": true, "rest": true, "db": true, "functions": true, "realtime": true, "kilerstack": true}

func (s *svc) logs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	service := q.Get("service")
	if service == "" {
		service = "auth"
	}
	if !logServices[service] {
		admin.WriteError(w, http.StatusBadRequest, "service must be auth, rest, db, functions, realtime or kilerstack")
		return
	}
	tail, _ := strconv.Atoi(q.Get("tail"))
	if tail <= 0 {
		tail = 200
	}
	tail = min(tail, 2000)
	filter := strings.ToLower(strings.TrimSpace(q.Get("q")))
	fetch := tail
	if filter != "" {
		fetch = min(tail*5, 5000)
	}
	var text string
	container := ""
	switch {
	case service == "kilerstack":
		container = names.Current().Product
		text = logbuf.Default.String(fetch)
	case service == "realtime" && s.a.Cfg.RealtimeBuiltin():
		// The built-in Realtime server has no container: its lines are in the kilerstack log.
		container = "kilerstack"
		var keep []string
		for _, l := range logbuf.Default.Tail(0) {
			if strings.Contains(l, "realtime") {
				keep = append(keep, l)
			}
		}
		if len(keep) > fetch {
			keep = keep[len(keep)-fetch:]
		}
		text = strings.Join(keep, "\n")
	default:
		cfg := s.a.Cfg
		switch service {
		case "db":
			container = cfg.DBHost()
		case "functions", "realtime":
			container = cfg.Name(service)
		default:
			ref := q.Get("ref")
			p, err := s.a.Manager.Get(r.Context(), ref)
			if err != nil {
				admin.WriteError(w, http.StatusNotFound, "project not found")
				return
			}
			container = cfg.Name(ref, service)
			if rt := s.a.Manager.AuthRuntime(); service == "auth" && p.AuthMode == project.AuthBuiltin && rt != nil {
				// GoTrue runs in this process: its log lines are in memory.
				container = "builtin"
				text = rt.Logs(ref, fetch)
				goto parsed
			}
		}
		info, err := s.a.Manager.Docker.Inspect(r.Context(), container)
		if err != nil {
			admin.WriteError(w, http.StatusServiceUnavailable, "docker is not reachable: "+err.Error())
			return
		}
		if info == nil {
			admin.WriteJSON(w, http.StatusNotFound, map[string]any{"message": "Container " + container + " does not exist.", "container": container})
			return
		}
		text, err = s.a.Manager.Docker.Logs(r.Context(), container, fetch)
		if err != nil {
			admin.WriteError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
	}
parsed:
	lines := []string{}
	scope := newScoper(service, q.Get("ref"))
	if scope != nil {
		if _, err := s.a.Manager.Get(r.Context(), scope.ref); err != nil {
			admin.WriteError(w, http.StatusNotFound, "project not found")
			return
		}
	}
	for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if l == "" {
			continue
		}
		if !scope.keep(l) {
			continue
		}
		l = RedactLine(l)
		if filter != "" && !strings.Contains(strings.ToLower(l), filter) {
			continue
		}
		lines = append(lines, l)
	}
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"service": service, "container": container, "lines": lines})
}

func (s *svc) instance(w http.ResponseWriter, r *http.Request) {
	c := s.a.Cfg
	var free, total uint64
	var st syscall.Statfs_t
	if err := syscall.Statfs(c.DataDir, &st); err == nil {
		free, total = uint64(st.Bavail)*uint64(st.Bsize), uint64(st.Blocks)*uint64(st.Bsize)
	}
	mode := "path"
	if c.BaseDomain != "" {
		mode = "host"
	}
	src := "generated, stored in the data directory"
	if names.Getenv("KILERSTACK_ADMIN_PASSWORD") != "" {
		src = "env"
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{
		"version": admin.Version, "instance": c.Instance, "url_mode": mode, "base_domain": c.BaseDomain,
		"listen": c.Listen, "public_url": c.PublicURL, "data_dir": c.DataDir,
		"internal_url": c.InternalBaseURL(s.a.Cluster.GatewayIP(r.Context())),
		"disk_free":    free, "disk_total": total,
		"admin_password": src,
		"images": map[string]string{"postgres": tag(c.PostgresImage), "gotrue": tag(config.ImageGoTrue),
			"postgrest": tag(config.ImagePostgREST), "edge_runtime": tag(config.ImageEdgeRuntime)},
	})
}

// tag cuts the registry host and path off an image name.
func tag(image string) string {
	if i := strings.LastIndex(image, "/"); i >= 0 {
		return image[i+1:]
	}
	return image
}
