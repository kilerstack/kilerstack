package dbadmin

// Running queries of the project database (pg_stat_activity).
//
//	GET  /api/admin/projects/{ref}/sql/activity
//	POST /api/admin/projects/{ref}/sql/activity/cancel   {pid, terminate}
//
// Cancel calls pg_cancel_backend (stops the running query, the session stays).
// Terminate calls pg_terminate_backend (closes the session). Both only touch
// client sessions of this project's database, never the admin connection that
// answers the request.

import (
	"context"
	"net/http"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Session is one row of pg_stat_activity.
type Session struct {
	PID         int32   `json:"pid"`
	User        string  `json:"user"`
	Application string  `json:"application"`
	State       string  `json:"state"`
	WaitType    string  `json:"wait_type,omitempty"`
	Wait        string  `json:"wait,omitempty"`
	Query       string  `json:"query"`
	Seconds     float64 `json:"seconds"`
	BlockedBy   []int32 `json:"blocked_by"`
	Client      string  `json:"client,omitempty"`
}

// ActivityStats are the counters above the session list.
type ActivityStats struct {
	Connections    int     `json:"connections"` // client sessions of the whole instance
	MaxConnections int     `json:"max_connections"`
	Mine           int     `json:"mine"` // sessions on this project's database
	Active         int     `json:"active"`
	IdleInTx       int     `json:"idle_in_transaction"`
	Blocked        int     `json:"blocked"`
	TopBlocker     int32   `json:"top_blocker,omitempty"`
	Longest        float64 `json:"longest_seconds"`
}

func init() {
	regProject("GET /api/admin/projects/{ref}/sql/activity", (*api).activity)
	regProject("POST /api/admin/projects/{ref}/sql/activity/cancel", (*api).activityCancel)
}

func (x *api) activity(w http.ResponseWriter, r *http.Request, p *project.Project) {
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	var st ActivityStats
	if err := conn.QueryRow(r.Context(), `select
		(select count(*) from pg_stat_activity where backend_type = 'client backend')::int,
		current_setting('max_connections')::int`).Scan(&st.Connections, &st.MaxConnections); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows, err := conn.Query(r.Context(), `select pid, coalesce(usename, ''), coalesce(application_name, ''), coalesce(state, ''),
		coalesce(wait_event_type, ''), coalesce(wait_event, ''), left(coalesce(query, ''), 2000),
		coalesce(extract(epoch from now() - case when state = 'active' then query_start else state_change end), 0)::float8,
		coalesce(pg_blocking_pids(pid), '{}'), coalesce(client_addr::text, '')
		from pg_stat_activity
		where datname = $1 and backend_type = 'client backend' and pid <> pg_backend_pid()
		order by (state = 'active') desc, query_start asc nulls last, pid`, p.DBName)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []Session{}
	blockers := map[int32]int{}
	for rows.Next() {
		var s Session
		if err := rows.Scan(&s.PID, &s.User, &s.Application, &s.State, &s.WaitType, &s.Wait, &s.Query, &s.Seconds, &s.BlockedBy, &s.Client); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if s.BlockedBy == nil {
			s.BlockedBy = []int32{}
		}
		st.Mine++
		switch s.State {
		case "active":
			st.Active++
			if s.Seconds > st.Longest {
				st.Longest = s.Seconds
			}
		case "idle in transaction", "idle in transaction (aborted)":
			st.IdleInTx++
		}
		if len(s.BlockedBy) > 0 {
			st.Blocked++
			for _, b := range s.BlockedBy {
				blockers[b]++
			}
		}
		out = append(out, s)
	}
	top := 0
	for pid, n := range blockers {
		if n > top || (n == top && pid < st.TopBlocker) {
			top, st.TopBlocker = n, pid
		}
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"sessions": out, "stats": st})
}

func (x *api) activityCancel(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		PID       int32 `json:"pid"`
		Terminate bool  `json:"terminate"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	if b.PID < 1 {
		admin.WriteError(w, http.StatusBadRequest, "pid is required")
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	fn := "pg_cancel_backend"
	if b.Terminate {
		fn = "pg_terminate_backend"
	}
	var done *bool
	err := conn.QueryRow(r.Context(), `select `+fn+`(pid) from pg_stat_activity
		where pid = $1 and datname = $2 and backend_type = 'client backend' and pid <> pg_backend_pid()`, b.PID, p.DBName).Scan(&done)
	if err != nil || done == nil {
		admin.WriteError(w, http.StatusNotFound, "That session is gone. It may have finished already.")
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"ok": *done, "terminated": b.Terminate})
}
