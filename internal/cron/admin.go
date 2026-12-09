package cron

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/project"
)

// JobView is one cron job with its last run (panel: Cron).
type JobView struct {
	ID       int64      `json:"id"`
	Name     *string    `json:"name"`
	Schedule string     `json:"schedule"`
	Command  string     `json:"command"`
	Active   bool       `json:"active"`
	Database string     `json:"database"`
	Username string     `json:"username"`
	NextRun  *time.Time `json:"next_run"` // nil when the job is inactive or kilerstack does not run it
	LastRun  *RunView   `json:"last_run"`
}

// RunView is one row of cron.job_run_details.
type RunView struct {
	RunID     int64      `json:"run_id"`
	JobID     *int64     `json:"job_id"`
	JobName   *string    `json:"job_name,omitempty"`
	Status    *string    `json:"status"`
	Message   *string    `json:"return_message"`
	StartTime *time.Time `json:"start_time"`
	EndTime   *time.Time `json:"end_time"`
	Command   *string    `json:"command,omitempty"`
}

// withDB resolves {ref} and opens a superuser connection to the project database.
func (s *service) withDB(w http.ResponseWriter, r *http.Request) (*pgx.Conn, context.Context, func(), bool) {
	p, err := s.app.Manager.Get(r.Context(), r.PathValue("ref"))
	if err != nil {
		if errors.Is(err, project.ErrNotFound) {
			admin.WriteError(w, http.StatusNotFound, "project not found")
		} else {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
		}
		return nil, nil, nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	conn, err := s.app.Manager.AdminConn(ctx, p.DBName)
	if err != nil {
		cancel()
		admin.WriteError(w, http.StatusServiceUnavailable, "project database is not reachable")
		return nil, nil, nil, false
	}
	return conn, ctx, func() {
		conn.Close(context.WithoutCancel(ctx))
		cancel()
	}, true
}

// listJobs answers GET /api/admin/projects/{ref}/cron/jobs
//
//	{"jobs":[JobView...]}
func (s *service) listJobs(w http.ResponseWriter, r *http.Request) {
	conn, ctx, done, ok := s.withDB(w, r)
	if !ok {
		return
	}
	defer done()
	rows, err := conn.Query(ctx, `
		select j.jobid, j.jobname, j.schedule, j.command, j.active, j.database, j.username,
		       d.runid, d.status, d.return_message, d.start_time, d.end_time
		from cron.job j
		left join lateral (
		  select runid, status, return_message, start_time, end_time from cron.job_run_details
		  where jobid = j.jobid order by runid desc limit 1) d on true
		order by j.jobid`)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	run := s.runnerFor(r.PathValue("ref"))
	out := []JobView{}
	for rows.Next() {
		var j JobView
		var runid *int64
		var last RunView
		if err := rows.Scan(&j.ID, &j.Name, &j.Schedule, &j.Command, &j.Active, &j.Database, &j.Username,
			&runid, &last.Status, &last.Message, &last.StartTime, &last.EndTime); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if runid != nil {
			last.RunID = *runid
			j.LastRun = &last
		}
		if run != nil && j.Active {
			if t := run.nextRun(j.ID); !t.IsZero() {
				j.NextRun = &t
			}
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"jobs": out})
}

// setActive answers PUT /api/admin/projects/{ref}/cron/jobs/{id} {"active": bool}
// and returns {"id": n, "active": bool}. 404 for an unknown job.
func (s *service) setActive(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		admin.WriteError(w, http.StatusBadRequest, "job id must be a number")
		return
	}
	var body struct {
		Active *bool `json:"active"`
	}
	if !admin.ReadJSON(w, r, &body) {
		return
	}
	if body.Active == nil {
		admin.WriteError(w, http.StatusBadRequest, `body must be {"active": true|false}`)
		return
	}
	conn, ctx, done, ok := s.withDB(w, r)
	if !ok {
		return
	}
	defer done()
	tag, err := conn.Exec(ctx, `update cron.job set active = $2 where jobid = $1`, id, *body.Active)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		admin.WriteError(w, http.StatusNotFound, "job not found")
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"id": id, "active": *body.Active})
}

// listRuns answers GET /api/admin/projects/{ref}/cron/runs
// with query job_id, status (starting|running|succeeded|failed), limit
// (default 50, max 500) and before=<run id> for paging.
//
//	{"runs":[RunView...], "next_before": <run id or null>}
func (s *service) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 50
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		limit = min(n, 500)
	}
	var jobID, before *int64
	if v := q.Get("job_id"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			admin.WriteError(w, http.StatusBadRequest, "job_id must be a number")
			return
		}
		jobID = &n
	}
	if n, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && n > 0 {
		before = &n
	}
	var status *string
	if v := q.Get("status"); v != "" {
		switch v {
		case "starting", "running", "succeeded", "failed":
			status = &v
		default:
			admin.WriteError(w, http.StatusBadRequest, "status must be starting, running, succeeded or failed")
			return
		}
	}
	conn, ctx, done, ok := s.withDB(w, r)
	if !ok {
		return
	}
	defer done()
	rows, err := conn.Query(ctx, `
		select d.runid, d.jobid, j.jobname, d.status, d.return_message, d.start_time, d.end_time, d.command
		from cron.job_run_details d left join cron.job j on j.jobid = d.jobid
		where ($2::bigint is null or d.jobid = $2) and ($3::text is null or d.status = $3)
		  and ($4::bigint is null or d.runid < $4)
		order by d.runid desc limit $1`, limit+1, jobID, status, before)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []RunView{}
	for rows.Next() {
		var x RunView
		if err := rows.Scan(&x.RunID, &x.JobID, &x.JobName, &x.Status, &x.Message, &x.StartTime, &x.EndTime, &x.Command); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var next *int64
	if len(out) > limit {
		out = out[:limit]
		next = &out[limit-1].RunID
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"runs": out, "next_before": next})
}
