package pgnet

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/names"
)

// requestLog is the request log table: net._kilerstack_request_log
// (net._growbase_request_log with legacy names).
func requestLog() string { return "net." + names.Current().RequestLogTable }

// notifyChannel is "kilerstack_net" ("growbase_net" with legacy names).
var notifyChannel = names.Current().NetChannel

const (
	maxInFlight    = 8               // concurrent requests per project
	claimBatch     = 50              // rows taken from the queue at once
	pollEvery      = 5 * time.Second // fallback when no notification arrives
	cleanEvery     = 5 * time.Minute // old responses and log rows are removed
	responseTTL    = 6 * time.Hour   // pg_net.ttl default
	requestLogTTL  = 24 * time.Hour  // net._kilerstack_request_log retention
	reconnectDelay = 5 * time.Second
)

// worker sends the queued requests of one project database.
type worker struct {
	ref    string
	db     string
	cfg    *config.Config
	client *Client
	log    *slog.Logger

	cancel context.CancelFunc
	done   chan struct{}
	pool   *pgxpool.Pool
	sem    chan struct{} // limits requests in flight
	wg     sync.WaitGroup
}

func newWorker(cfg *config.Config, log *slog.Logger, ref, db string, client *Client) *worker {
	return &worker{ref: ref, db: db, cfg: cfg, client: client, log: log.With("component", "pgnet", "ref", ref),
		done: make(chan struct{}), sem: make(chan struct{}, maxInFlight)}
}

// start runs the worker in the background until stop is called.
func (w *worker) start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	w.cancel = cancel
	go func() {
		defer close(w.done)
		w.run(ctx)
	}()
}

// stop ends the worker and waits until it holds no database connection.
func (w *worker) stop() {
	w.cancel()
	select {
	case <-w.done:
	case <-time.After(15 * time.Second):
		w.log.Warn("pg_net worker did not stop in time")
	}
}

func (w *worker) run(ctx context.Context) {
	for ctx.Err() == nil {
		err := w.session(ctx)
		if err != nil && ctx.Err() == nil {
			w.log.Warn("pg_net worker: session ended", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(reconnectDelay):
		}
	}
}

func (w *worker) session(ctx context.Context) error {
	pcfg, err := pgxpool.ParseConfig(w.cfg.HostDSN(w.db))
	if err != nil {
		return err
	}
	pcfg.MaxConns = 2
	pcfg.MinConns = 0
	pcfg.MaxConnIdleTime = 20 * time.Second
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	if err != nil {
		return err
	}
	w.pool = pool
	defer func() {
		w.wg.Wait() // no request may use the pool after it closes
		pool.Close()
	}()

	conn, err := pgx.ConnectConfig(ctx, mustConnConfig(w.cfg.HostDSN(w.db)))
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, "listen "+notifyChannel); err != nil {
		return err
	}
	var lastClean time.Time
	for ctx.Err() == nil {
		if err := w.drain(ctx, conn); err != nil {
			return err
		}
		if time.Since(lastClean) > cleanEvery {
			lastClean = time.Now()
			if err := w.clean(ctx, conn); err != nil {
				return err
			}
		}
		wctx, cancel := context.WithTimeout(ctx, pollEvery)
		_, err := conn.WaitForNotification(wctx)
		cancel()
		if err != nil && !pgconn.Timeout(err) && ctx.Err() == nil {
			return err
		}
	}
	return nil
}

func mustConnConfig(dsn string) *pgx.ConnConfig {
	c, err := pgx.ParseConfig(dsn)
	if err != nil {
		panic(err) // DSN is built by config.HostDSN
	}
	c.ConnectTimeout = 10 * time.Second
	return c
}

// drain takes queued requests until the queue is empty and starts them.
func (w *worker) drain(ctx context.Context, conn *pgx.Conn) error {
	for ctx.Err() == nil {
		free := cap(w.sem) - len(w.sem)
		if free == 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(50 * time.Millisecond):
			}
			continue
		}
		reqs, err := claim(ctx, conn, min(free, claimBatch))
		if err != nil {
			return err
		}
		if len(reqs) == 0 {
			return nil
		}
		for _, r := range reqs {
			w.sem <- struct{}{}
			w.wg.Add(1)
			go func(r Request) {
				defer func() { <-w.sem; w.wg.Done() }()
				w.handle(ctx, r)
			}(r)
		}
	}
	return nil
}

// claim removes up to n requests from the queue and returns them.
func claim(ctx context.Context, conn *pgx.Conn, n int) ([]Request, error) {
	rows, err := conn.Query(ctx, `
		delete from net.http_request_queue q
		using (select id from net.http_request_queue order by id limit $1 for update skip locked) s
		where q.id = s.id
		returning q.id, q.method::text, q.url, q.headers, q.body, q.timeout_milliseconds`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Request
	for rows.Next() {
		var r Request
		var hdr []byte
		if err := rows.Scan(&r.ID, &r.Method, &r.URL, &hdr, &r.Body, &r.TimeoutMS); err != nil {
			return nil, err
		}
		r.Headers = hdr
		out = append(out, r)
	}
	return out, rows.Err()
}

func (w *worker) handle(ctx context.Context, r Request) {
	res := w.client.Do(ctx, r)
	// Store the result even when kilerstack is stopping.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := store(wctx, w.pool, r, res); err != nil {
		w.log.Warn("pg_net: cannot store response", "id", r.ID, "err", err)
	}
}

func store(ctx context.Context, pool *pgxpool.Pool, r Request, res *Response) error {
	var hdr []byte
	if res.Headers != nil {
		hdr, _ = json.Marshal(res.Headers)
	}
	ms := int(res.Duration / time.Millisecond)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `
		insert into net._http_response(id, status_code, content_type, headers, content, timed_out, error_msg)
		values ($1, $2, $3, $4::jsonb, $5, $6, $7)`,
		r.ID, res.StatusCode, res.ContentType, nullJSON(hdr), res.Content, res.TimedOut, res.ErrorMsg); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into `+requestLog()+`(id, method, url, status_code, timed_out, error_msg, duration_ms)
		values ($1, $2, $3, $4, $5, $6, $7)`,
		r.ID, strings.ToUpper(r.Method), truncate(r.URL, 2000), res.StatusCode, res.TimedOut, res.ErrorMsg, ms); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func nullJSON(b []byte) any {
	if b == nil {
		return nil
	}
	return string(b)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// clean removes responses older than pg_net.ttl and old log rows.
func (w *worker) clean(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Exec(ctx, `delete from net._http_response where created < now() - make_interval(secs => $1)`,
		responseTTL.Seconds()); err != nil && !isMissing(err) {
		return err
	}
	if _, err := conn.Exec(ctx, `delete from `+requestLog()+` where created < now() - make_interval(secs => $1)`,
		requestLogTTL.Seconds()); err != nil && !isMissing(err) {
		return err
	}
	return nil
}

func isMissing(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "42P01" || pe.Code == "3F000")
}
