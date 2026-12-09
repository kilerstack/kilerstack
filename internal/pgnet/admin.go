package pgnet

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/project"
)

// RequestRow is one entry of the request log (panel: Cron > pg_net requests).
type RequestRow struct {
	ID         int64     `json:"id"`
	Method     string    `json:"method"`
	URL        string    `json:"url"`
	StatusCode *int      `json:"status_code"`
	TimedOut   bool      `json:"timed_out"`
	ErrorMsg   *string   `json:"error_msg"`
	DurationMS *int      `json:"duration_ms"`
	Created    time.Time `json:"created"`
}

// listRequests answers GET /api/admin/projects/{ref}/net/requests
// with query status=all|ok|error (default all), limit (default 50, max 500)
// and before=<id> for paging (rows with a smaller id).
//
//	{"requests":[RequestRow...], "queued": <requests waiting>, "next_before": <id or null>}
func (s *service) listRequests(w http.ResponseWriter, r *http.Request) {
	a := s.app
	p, err := a.Manager.Get(r.Context(), r.PathValue("ref"))
	if err != nil {
		if errors.Is(err, project.ErrNotFound) {
			admin.WriteError(w, http.StatusNotFound, "project not found")
			return
		}
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	q := r.URL.Query()
	limit := 50
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		limit = min(n, 500)
	}
	var before *int64
	if n, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && n > 0 {
		before = &n
	}
	var cond string
	switch q.Get("status") {
	case "", "all":
		cond = "true"
	case "ok":
		cond = "error_msg is null and status_code < 400"
	case "error":
		cond = "(error_msg is not null or status_code >= 400)"
	default:
		admin.WriteError(w, http.StatusBadRequest, "status must be all, ok or error")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	conn, err := a.Manager.AdminConn(ctx, p.DBName)
	if err != nil {
		admin.WriteError(w, http.StatusServiceUnavailable, "project database is not reachable")
		return
	}
	defer conn.Close(context.WithoutCancel(ctx))
	rows, err := conn.Query(ctx, `
		select id, method, url, status_code, timed_out, error_msg, duration_ms, created
		from net._kilerstack_request_log
		where `+cond+` and ($2::bigint is null or id < $2)
		order by id desc limit $1`, limit+1, before)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := []RequestRow{}
	for rows.Next() {
		var x RequestRow
		if err := rows.Scan(&x.ID, &x.Method, &x.URL, &x.StatusCode, &x.TimedOut, &x.ErrorMsg, &x.DurationMS, &x.Created); err != nil {
			rows.Close()
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, x)
	}
	rows.Close()
	var next *int64
	if len(out) > limit {
		out = out[:limit]
		next = &out[limit-1].ID
	}
	var queued int64
	if err := conn.QueryRow(ctx, `select count(*) from net.http_request_queue`).Scan(&queued); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"requests": out, "queued": queued, "next_before": next})
}
