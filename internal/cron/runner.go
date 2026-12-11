package cron

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/names"
)

// notifyChannel is "kilerstack_cron" ("growbase_cron" with legacy names).
var notifyChannel = names.Current().CronChannel

const (
	maxConcurrent    = 8                // jobs running at once per project
	reloadEvery      = 30 * time.Second // full reload of cron.job even without a notification
	cleanEvery       = 10 * time.Minute
	historyRetention = 7 * 24 * time.Hour // cron.job_run_details rows older than this are removed
	reconnectDelay   = 5 * time.Second
	waitingDelay     = 30 * time.Second
	// DefaultJobTimeout is how long one job may run. Override it with
	// KILERSTACK_CRON_JOB_TIMEOUT (a Go duration such as "10m").
	DefaultJobTimeout = 5 * time.Minute
)

// job is one row of cron.job.
type job struct {
	ID       int64
	Name     string
	Schedule string
	Command  string
	Database string
	Username string
}

// jobState is the in-memory schedule of an active job.
type jobState struct {
	job
	sched *Schedule
	next  time.Time // zero = never
}

// runner runs the cron jobs of one project database.
type runner struct {
	ref     string
	db      string
	cfg     *config.Config
	log     *slog.Logger
	timeout time.Duration

	cancel context.CancelFunc
	done   chan struct{}

	mu      sync.Mutex // guards jobs and running
	jobs    map[int64]*jobState
	running map[int64]bool

	sem chan struct{}
	wg  sync.WaitGroup
}

func newRunner(cfg *config.Config, log *slog.Logger, ref, db string, timeout time.Duration) *runner {
	return &runner{ref: ref, db: db, cfg: cfg, log: log.With("component", "cron", "ref", ref), timeout: timeout,
		done: make(chan struct{}), jobs: map[int64]*jobState{}, running: map[int64]bool{},
		sem: make(chan struct{}, maxConcurrent)}
}

func (r *runner) start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	r.cancel = cancel
	go func() {
		defer close(r.done)
		r.loop(ctx)
	}()
}

// stop ends the runner. It cancels running jobs and returns when no database
// connection of this runner is left open.
func (r *runner) stop() {
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(15 * time.Second):
		r.log.Warn("cron runner did not stop in time")
	}
}

// nextRun returns the next planned start of a job (zero when unknown).
func (r *runner) nextRun(id int64) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.jobs[id]; st != nil {
		return st.next
	}
	return time.Time{}
}

func (r *runner) loop(ctx context.Context) {
	for ctx.Err() == nil {
		delay := reconnectDelay
		err := r.session(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, errOtherInstance):
			r.log.Warn("another kilerstack process runs the cron jobs of this project; waiting")
			delay = waitingDelay
		case isMissing(err):
			r.log.Debug("cron schema is not in the project database yet", "err", err)
			delay = waitingDelay
		case err != nil:
			r.log.Warn("cron runner: session ended", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
}

var errOtherInstance = errors.New("cron jobs are run by another process")

func isMissing(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "42P01" || pe.Code == "3F000" || pe.Code == "42883")
}

// session connects, takes the project lock and runs the schedule until an error.
func (r *runner) session(ctx context.Context) error {
	pcfg, err := pgxpool.ParseConfig(r.cfg.HostDSN(r.db))
	if err != nil {
		return err
	}
	pcfg.MaxConns = 3
	pcfg.MinConns = 0
	pcfg.MaxConnIdleTime = 20 * time.Second
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	if err != nil {
		return err
	}
	defer func() {
		r.wg.Wait() // jobs write their result through the pool
		pool.Close()
	}()

	cc, err := pgx.ParseConfig(r.cfg.HostDSN(r.db))
	if err != nil {
		return err
	}
	cc.ConnectTimeout = 10 * time.Second
	conn, err := pgx.ConnectConfig(ctx, cc)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))

	// One kilerstack process per project runs the jobs. The lock lives as long as this connection.
	var got bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock(hashtext($1))`, names.Current().CronLock).Scan(&got); err != nil {
		return err
	}
	if !got {
		return errOtherInstance
	}
	// Runs that were in progress when the last process stopped can never finish.
	if _, err := conn.Exec(ctx, `update cron.job_run_details
		set status = 'failed', return_message = 'interrupted: kilerstack stopped while the job ran', end_time = now()
		where status in ('starting', 'running')`); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "listen "+notifyChannel); err != nil {
		return err
	}

	var lastReload, lastClean time.Time
	dirty := true
	for ctx.Err() == nil {
		if dirty || time.Since(lastReload) > reloadEvery {
			if err := r.reload(ctx, conn); err != nil {
				return err
			}
			lastReload, dirty = time.Now(), false
		}
		if time.Since(lastClean) > cleanEvery {
			lastClean = time.Now()
			if _, err := conn.Exec(ctx, `delete from cron.job_run_details where end_time < now() - make_interval(secs => $1)`,
				historyRetention.Seconds()); err != nil {
				return err
			}
		}
		r.fireDue(ctx, pool, time.Now())

		wait := r.untilNext(time.Now())
		wctx, cancel := context.WithTimeout(ctx, wait)
		_, err := conn.WaitForNotification(wctx)
		cancel()
		switch {
		case err == nil:
			dirty = true
		case pgconn.Timeout(err) || ctx.Err() != nil:
		default:
			return err
		}
	}
	return nil
}

// untilNext is how long to wait for the next job, at most reloadEvery.
func (r *runner) untilNext(now time.Time) time.Duration {
	wait := reloadEvery
	r.mu.Lock()
	for _, st := range r.jobs {
		if !st.next.IsZero() {
			if d := st.next.Sub(now); d < wait {
				wait = d
			}
		}
	}
	r.mu.Unlock()
	return max(wait, 5*time.Millisecond)
}

// reload reads cron.job and updates the in-memory schedule. A job whose
// schedule did not change keeps its planned time.
func (r *runner) reload(ctx context.Context, conn *pgx.Conn) error {
	rows, err := conn.Query(ctx, `select jobid, coalesce(jobname, ''), schedule, command, database, username
		from cron.job where active order by jobid`)
	if err != nil {
		return err
	}
	var list []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.ID, &j.Name, &j.Schedule, &j.Command, &j.Database, &j.Username); err != nil {
			rows.Close()
			return err
		}
		list = append(list, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[int64]bool{}
	for _, j := range list {
		seen[j.ID] = true
		old := r.jobs[j.ID]
		if old != nil && old.Schedule == j.Schedule {
			old.job = j // the command may have changed
			continue
		}
		sc, err := ParseSchedule(j.Schedule)
		if err != nil {
			r.log.Warn("cron job has an invalid schedule; it will not run", "job", j.ID, "err", err)
			r.jobs[j.ID] = &jobState{job: j}
			continue
		}
		r.jobs[j.ID] = &jobState{job: j, sched: sc, next: sc.Next(now)}
	}
	for id := range r.jobs {
		if !seen[id] {
			delete(r.jobs, id)
		}
	}
	return nil
}

// fireDue starts every job whose time has come. A job that still runs is skipped.
func (r *runner) fireDue(ctx context.Context, pool *pgxpool.Pool, now time.Time) {
	r.mu.Lock()
	var due []job
	ids := make([]int64, 0, len(r.jobs))
	for id := range r.jobs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		st := r.jobs[id]
		if st.sched == nil || st.next.IsZero() || now.Before(st.next) {
			continue
		}
		if st.sched.Interval > 0 {
			st.next = st.next.Add(st.sched.Interval)
			if !st.next.After(now) {
				st.next = now.Add(st.sched.Interval) // missed runs are not made up
			}
		} else {
			st.next = st.sched.Next(now)
		}
		if r.running[id] {
			r.log.Debug("cron job still runs; this start is skipped", "job", id)
			continue
		}
		select {
		case r.sem <- struct{}{}:
		default:
			r.log.Warn("too many cron jobs run at once; this start is skipped", "job", id)
			continue
		}
		r.running[id] = true
		due = append(due, st.job)
	}
	r.mu.Unlock()
	for _, j := range due {
		r.wg.Add(1)
		go func(j job) {
			defer func() {
				r.mu.Lock()
				delete(r.running, j.ID)
				r.mu.Unlock()
				<-r.sem
				r.wg.Done()
			}()
			r.runJob(ctx, pool, j)
		}(j)
	}
}

// runJob runs one job as the postgres role (or the plugin login of the job;
// a plugin job may call a plugin function instead, see CallFunc) and records
// the result in cron.job_run_details.
func (r *runner) runJob(ctx context.Context, pool *pgxpool.Pool, j job) {
	jctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	var call func(context.Context, string) (string, string)
	if callFn != nil {
		call = callFn(r.db, j.Username, j.Name, j.Command)
	}
	var conn *pgx.Conn
	var err error
	if call == nil {
		conn, err = r.connectJob(jctx, j)
	}
	var pid *int32
	if err == nil && conn != nil {
		p := int32(conn.PgConn().PID())
		pid = &p
		defer conn.Close(context.WithoutCancel(ctx))
	}
	// Bookkeeping must outlive a cancelled context (shutdown, timeout).
	bctx, bcancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer bcancel()
	var runid int64
	start := time.Now()
	status, msg := "running", ""
	if err != nil {
		status, msg = "failed", "connection failed: "+err.Error()
	}
	ierr := pool.QueryRow(bctx, `insert into cron.job_run_details(jobid, job_pid, database, username, command, status, start_time)
		values ($1, $2, $3, $4, $5, $6, $7) returning runid`, j.ID, pid, j.Database, j.Username, j.Command, status, start).Scan(&runid)
	if ierr != nil {
		r.log.Warn("cron: cannot record job start", "job", j.ID, "err", ierr)
	}
	switch {
	case call != nil:
		status, msg = call(jctx, r.ref)
	case err == nil:
		status, msg = r.exec(jctx, conn, j.Command)
	}
	if status == "failed" {
		r.log.Info("cron job failed", "job", j.ID, "name", j.Name, "err", msg)
	}
	if ierr == nil {
		if _, err := pool.Exec(bctx, `update cron.job_run_details set status = $2, return_message = $3, end_time = now()
			where runid = $1`, runid, status, msg); err != nil {
			r.log.Warn("cron: cannot record job result", "job", j.ID, "err", err)
		}
	}
}

// exec runs the command as one simple-protocol query (several statements are
// one implicit transaction, like pg_cron). It returns the status and the
// message for job_run_details.
func (r *runner) exec(ctx context.Context, conn *pgx.Conn, command string) (status, msg string) {
	mrr := conn.PgConn().Exec(ctx, command)
	var tag string
	for mrr.NextResult() {
		rr := mrr.ResultReader()
		for rr.NextRow() { // rows are not kept
		}
		ct, err := rr.Close()
		if err != nil {
			break
		}
		tag = ct.String()
	}
	if err := mrr.Close(); err != nil {
		return "failed", errorText(ctx, err, r.timeout)
	}
	return "succeeded", tag
}

func errorText(ctx context.Context, err error, timeout time.Duration) string {
	var pe *pgconn.PgError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Sprintf("job timed out after %s", timeout)
	case errors.Is(ctx.Err(), context.Canceled):
		return "interrupted: kilerstack stopped while the job ran"
	case errors.As(err, &pe):
		return pe.Message
	}
	return err.Error()
}

// connectJob opens the connection a job runs on. Jobs run as the postgres
// role. If that role cannot log in with the instance password, the
// connection uses the superuser and switches with SET ROLE.
//
// A job whose username is a login that a JobLogin provider knows (a plugin
// login) runs as that login with its own password. It never falls back to
// postgres: a failed login fails the job.
func (r *runner) connectJob(ctx context.Context, j job) (*pgx.Conn, error) {
	if loginFn != nil {
		if pw, ok := loginFn(r.cfg, r.db, j.Username); ok {
			return r.dialAs(ctx, j.Username, pw)
		}
	}
	conn, err := r.dial(ctx, "postgres")
	if err == nil {
		return conn, nil
	}
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || (pe.Code != "28P01" && pe.Code != "28000") {
		return nil, err
	}
	conn, err = r.dial(ctx, "supabase_admin")
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, "set role postgres"); err != nil {
		conn.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	return conn, nil
}

func (r *runner) dial(ctx context.Context, role string) (*pgx.Conn, error) {
	return r.dialAs(ctx, role, r.cfg.DBPassword)
}

func (r *runner) dialAs(ctx context.Context, role, password string) (*pgx.Conn, error) {
	u, err := url.Parse(r.cfg.HostDSN(r.db))
	if err != nil {
		return nil, err
	}
	u.User = url.UserPassword(role, password)
	q := u.Query()
	q.Set("application_name", names.Current().CronAppName)
	u.RawQuery = q.Encode()
	cc, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, err
	}
	cc.ConnectTimeout = 10 * time.Second
	cc.RuntimeParams["statement_timeout"] = fmt.Sprintf("%d", r.timeout.Milliseconds())
	cc.RuntimeParams["idle_in_transaction_session_timeout"] = fmt.Sprintf("%d", r.timeout.Milliseconds())
	return pgx.ConnectConfig(ctx, cc)
}
