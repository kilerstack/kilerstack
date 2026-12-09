package realtime

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
)

// Slot is one logical replication slot with the WAL it holds back.
type Slot struct {
	Name       string `json:"name"`
	Database   string `json:"database"`
	Active     bool   `json:"active"`
	Temporary  bool   `json:"temporary"`
	WalStatus  string `json:"wal_status"`
	RetainedKB int64  `json:"retained_kb"` // WAL between restart_lsn and the current LSN
}

// Status is the body of GET /api/admin/realtime.
type Status struct {
	Mode      string `json:"mode"` // container or builtin
	Image     string `json:"image"`
	Container string `json:"container"`
	Running   bool   `json:"running"`
	Memory    string `json:"memory,omitempty"`
	Tenants   int    `json:"tenants"`
	Sockets   int    `json:"sockets,omitempty"`  // builtin: open WebSockets
	Channels  int    `json:"channels,omitempty"` // builtin: joined channels
	Slots     []Slot `json:"slots"`
}

type statusHandler struct{ a *app.App }

// ServeHTTP answers GET /api/admin/realtime: container state, memory, the
// number of registered tenants and the replication slots (panel slot monitor).
func (h statusHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	m := h.a.Manager
	st := Status{Mode: "container", Image: Image, Container: containerName(m.Cfg), Slots: []Slot{}}
	if m.Cfg.RealtimeBuiltin() {
		// The server runs inside this process: no container, memory is the process heap.
		st.Mode, st.Image, st.Container, st.Running, st.Memory = "builtin", "builtin", "", true, builtinMemory()
		stats := builtinEngine(m).Stats()
		st.Tenants = len(stats)
		for _, t := range stats {
			st.Sockets += t.Sockets
			st.Channels += t.Channels
		}
	} else {
		info, err := m.Docker.Inspect(ctx, st.Container)
		if err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if info != nil && info.Running {
			st.Running = true
			if out, err := m.Docker.Run(ctx, "stats", "--no-stream", "--format", "{{.MemUsage}}", st.Container); err == nil {
				st.Memory = strings.TrimSpace(out)
			}
			var list struct {
				Data []struct{} `json:"data"`
			}
			if _, err := svc.call(ctx, m.Cfg, http.MethodGet, "/api/tenants", nil, &list); err == nil {
				st.Tenants = len(list.Data)
			}
		}
	}
	conn, err := m.AdminConn(ctx, "template1")
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer conn.Close(context.WithoutCancel(ctx))
	rows, err := conn.Query(ctx, `select slot_name::text, coalesce(database, ''), active, temporary,
			coalesce(wal_status, ''),
			coalesce((pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn) / 1024)::bigint, 0)
		from pg_replication_slots where slot_type = 'logical' order by slot_name`)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	for rows.Next() {
		var s Slot
		if err := rows.Scan(&s.Name, &s.Database, &s.Active, &s.Temporary, &s.WalStatus, &s.RetainedKB); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		st.Slots = append(st.Slots, s)
	}
	admin.WriteJSON(w, http.StatusOK, st)
}
