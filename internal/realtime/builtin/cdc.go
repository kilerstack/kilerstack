package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// postgres_changes through logical decoding.
//
// One worker per project. It owns one database connection and, on it, one
// temporary logical replication slot (wal2json). Temporary means: when the
// connection ends, so does the slot, and a dead server cannot make WAL pile up.
//
// Every binding of a channel is one row in realtime.subscription. The
// Supabase function realtime.list_changes_sync reads the slot, evaluates the
// filters and the row level security of every subscriber (apply_rls) and
// returns, per change, the subscription ids that may see it. The worker maps
// ids back to channels. It reads the slot when the WAL moved (a cheap
// pg_current_wal_flush_lsn check every PollInterval), so an idle project costs
// almost nothing and an event arrives within a few milliseconds.

const (
	publication   = "supabase_realtime"
	pollBatch     = 500
	maxRecordSize = 1024 * 1024
)

var errNotConnected = errors.New("replication is not connected")

// subError is a subscription that cannot be created (not published, bad
// filter). It is not a connection problem.
type subError struct{ msg string }

func (e *subError) Error() string { return e.msg }

type cdcReq struct {
	fn  func(ctx context.Context, conn *pgx.Conn) error
	res chan error
}

type cdcWorker struct {
	t      *Tenant
	ctx    context.Context
	cancel context.CancelFunc
	reqs   chan cdcReq
	done   chan struct{}
	up     atomic.Bool

	pending   atomic.Int32 // joins that hold the worker
	idleMu    sync.Mutex
	idleTimer *time.Timer

	routesMu sync.RWMutex
	routes   map[string]*pgBinding // subscription uuid -> binding

	lastLSN    string
	lastPoll   time.Time
	hot        int
	cleaned    bool
	failures   int       // consecutive poll errors from Postgres
	pauseUntil time.Time // no poll before this time after an error
}

func newCDC(t *Tenant) *cdcWorker {
	ctx, cancel := context.WithCancel(context.Background())
	return &cdcWorker{t: t, ctx: ctx, cancel: cancel, reqs: make(chan cdcReq, 256), done: make(chan struct{}), routes: map[string]*pgBinding{}}
}

func (w *cdcWorker) running() bool { return w.up.Load() }

// release ends the hold of ensureCDC and starts the idle timer when no route is left.
func (w *cdcWorker) release() {
	w.pending.Add(-1)
	w.armIdle()
}

func (w *cdcWorker) cancelIdle() {
	w.idleMu.Lock()
	if w.idleTimer != nil {
		w.idleTimer.Stop()
		w.idleTimer = nil
	}
	w.idleMu.Unlock()
}

// armIdle schedules the stop of a worker without routes.
func (w *cdcWorker) armIdle() {
	w.routesMu.RLock()
	n := len(w.routes)
	w.routesMu.RUnlock()
	if n > 0 || w.pending.Load() > 0 || w.t.srv.IdleStop <= 0 {
		return
	}
	w.idleMu.Lock()
	defer w.idleMu.Unlock()
	if w.idleTimer == nil {
		w.idleTimer = time.AfterFunc(w.t.srv.IdleStop, func() { w.t.retireCDC(w) })
	}
}

func (w *cdcWorker) start() { go w.run() }

// stop ends the worker and waits for it, so the slot is gone when it returns.
func (w *cdcWorker) stop() {
	w.cancel()
	select {
	case <-w.done:
	case <-time.After(10 * time.Second):
	}
}

func (w *cdcWorker) run() {
	defer close(w.done)
	var conn *pgx.Conn
	retry := time.Duration(0)
	tick := time.NewTicker(w.t.srv.PollInterval)
	defer tick.Stop()
	defer func() {
		if conn != nil {
			w.cleanup(conn)
			conn.Close(context.Background())
		}
		w.up.Store(false)
		w.failPending()
	}()
	for w.ctx.Err() == nil {
		if conn == nil {
			c, err := w.open()
			if err != nil {
				w.t.log().Warn("realtime: replication connect failed", "err", err)
				w.up.Store(false)
				// Answer queued requests with the error, then wait before the next try.
				until := time.After(retryDelay(&retry))
				for waiting := true; waiting; {
					select {
					case r := <-w.reqs:
						r.res <- err
					case <-until:
						waiting = false
					case <-w.ctx.Done():
						return
					}
				}
				continue
			}
			conn, retry = c, 0
			w.up.Store(true)
		}
		select {
		case r := <-w.reqs:
			err := r.fn(w.ctx, conn)
			r.res <- err
			if isConnErr(err) {
				conn.Close(context.Background())
				conn = nil
				w.up.Store(false)
			}
		case <-tick.C:
			if err := w.tick(conn); err != nil && w.ctx.Err() == nil {
				w.t.log().Warn("realtime: replication poll failed", "err", err)
				conn.Close(context.Background())
				conn = nil
				w.up.Store(false)
			}
		case <-w.ctx.Done():
		}
	}
}

func retryDelay(cur *time.Duration) time.Duration {
	if *cur == 0 {
		*cur = 500 * time.Millisecond
	} else if *cur < 10*time.Second {
		*cur *= 2
	}
	return *cur
}

func isConnErr(err error) bool {
	if err == nil || errors.Is(err, errNotConnected) {
		return false
	}
	var pe *pgconn.PgError
	var se *subError
	return !errors.As(err, &pe) && !errors.As(err, &se)
}

// failPending answers requests that will never run.
func (w *cdcWorker) failPending() {
	for {
		select {
		case r := <-w.reqs:
			r.res <- errNotConnected
		default:
			return
		}
	}
}

// open connects and creates the temporary slot.
func (w *cdcWorker) open() (*pgx.Conn, error) {
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	conn, err := w.t.connect(ctx, "kilerstack-realtime-cdc")
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*pgx.Conn, error) {
		conn.Close(context.Background())
		return nil, err
	}
	if err := EnsureSchema(ctx, conn); err != nil {
		return fail(err)
	}
	slot := w.t.config().SlotName
	for attempt := 0; ; attempt++ {
		_, err = conn.Exec(ctx, `select pg_create_logical_replication_slot($1, 'wal2json', true)`, slot)
		if err == nil {
			break
		}
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "42710" && attempt < 20 {
			// A slot of the same name is still around (a previous session ends).
			_, _ = conn.Exec(ctx, `select pg_terminate_backend(active_pid) from pg_replication_slots where slot_name = $1 and active_pid is not null`, slot)
			_, _ = conn.Exec(ctx, `select pg_drop_replication_slot($1) from pg_replication_slots where slot_name = $1 and not active`, slot)
			time.Sleep(200 * time.Millisecond)
			continue
		}
		return fail(fmt.Errorf("create replication slot: %w", err))
	}
	if !w.cleaned {
		// No subscriber of an earlier run is alive: their rows would only cost time.
		if _, err := conn.Exec(ctx, `delete from realtime.subscription`); err != nil {
			return fail(err)
		}
		w.cleaned = true
	}
	w.lastLSN, w.lastPoll, w.hot = "", time.Time{}, 1
	return conn, nil
}

// cleanup removes the rows of this worker's routes. The slot goes with the
// connection. It must not touch other rows: a newer worker may already have
// its own.
func (w *cdcWorker) cleanup(conn *pgx.Conn) {
	w.routesMu.RLock()
	ids := make([]string, 0, len(w.routes))
	for id := range w.routes {
		ids = append(ids, id)
	}
	w.routesMu.RUnlock()
	if len(ids) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = conn.Exec(ctx, `delete from realtime.subscription where subscription_id = any($1::uuid[])`, ids)
}

// tick looks at the WAL position and reads the slot when it moved.
func (w *cdcWorker) tick(conn *pgx.Conn) error {
	if time.Now().Before(w.pauseUntil) {
		return nil
	}
	ctx, cancel := context.WithTimeout(w.ctx, 60*time.Second)
	defer cancel()
	var lsn string
	if err := conn.QueryRow(ctx, `select pg_current_wal_flush_lsn()::text`).Scan(&lsn); err != nil {
		return err
	}
	if lsn != w.lastLSN {
		w.lastLSN, w.hot = lsn, 2
	}
	if w.hot == 0 && time.Since(w.lastPoll) < time.Second {
		return nil
	}
	if w.hot > 0 {
		w.hot--
	}
	w.lastPoll = time.Now()
	for {
		n, err := w.poll(ctx, conn)
		if err != nil {
			return err
		}
		w.failures = 0
		if n < pollBatch {
			return nil
		}
		w.hot = 2
	}
}

// poll reads one batch. It returns how many changes the slot gave.
func (w *cdcWorker) poll(ctx context.Context, conn *pgx.Conn) (int64, error) {
	rows, err := conn.Query(ctx, `select wal::text, subscription_ids::text[], errors, slot_changes_count
		from realtime.list_changes_sync($1, $2, $3, $4)`, publication, w.t.config().SlotName, pollBatch, maxRecordSize)
	if err != nil {
		return 0, err
	}
	type change struct {
		wal  string
		ids  []string
		errs []string
	}
	var list []change
	var count int64
	for rows.Next() {
		var wal *string
		var ids, errs []string
		var cnt int64
		if err := rows.Scan(&wal, &ids, &errs, &cnt); err != nil {
			rows.Close()
			return 0, err
		}
		count = cnt
		if wal != nil {
			list = append(list, change{*wal, ids, errs})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, c := range list {
		w.dispatch(c.wal, c.ids, c.errs)
	}
	return count, nil
}

// dispatch sends one change to the channels whose subscriptions matched.
func (w *cdcWorker) dispatch(wal string, ids, errs []string) {
	byCh := map[*Channel][]int64{}
	w.routesMu.RLock()
	for _, id := range ids {
		if b := w.routes[id]; b != nil {
			byCh[b.ch] = append(byCh[b.ch], b.id)
		}
	}
	w.routesMu.RUnlock()
	if len(byCh) == 0 {
		return
	}
	data := injectErrors(wal, errs)
	for ch, bids := range byCh {
		if !ch.isJoined() {
			continue
		}
		idsJSON, _ := json.Marshal(bids)
		p := make([]byte, 0, len(data)+len(idsJSON)+24)
		p = append(p, `{"data":`...)
		p = append(p, data...)
		p = append(p, `,"ids":`...)
		p = append(p, idsJSON...)
		p = append(p, '}')
		ch.c.send(&outMsg{Topic: ch.topic, Event: evPG, Payload: p})
	}
}

// injectErrors adds the errors field to the wal JSON object (null when empty).
func injectErrors(wal string, errs []string) []byte {
	wal = strings.TrimSpace(wal)
	body := strings.TrimSuffix(wal, "}")
	out := make([]byte, 0, len(wal)+32)
	out = append(out, body...)
	if strings.TrimSpace(body) != "{" {
		out = append(out, ',')
	}
	if len(errs) == 0 {
		out = append(out, `"errors":null}`...)
		return out
	}
	if !strings.Contains(wal, `"columns"`) {
		// An error row (no primary key, 401, 413) carries no data: Elixir sends empty ones.
		out = append(out, `"columns":[],"record":{},"commit_timestamp":null,`...)
	}
	e, _ := json.Marshal(errs)
	out = append(out, `"errors":`...)
	out = append(out, e...)
	out = append(out, '}')
	return out
}

// call runs fn on the worker's connection and waits for it.
func (w *cdcWorker) call(ctx context.Context, fn func(ctx context.Context, conn *pgx.Conn) error) error {
	r := cdcReq{fn: fn, res: make(chan error, 1)}
	select {
	case w.reqs <- r:
	case <-ctx.Done():
		return ctx.Err()
	case <-w.done:
		return errNotConnected
	}
	select {
	case err := <-r.res:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-w.done:
		return errNotConnected
	}
}

// ---- channel side ----

var validEvents = map[string]bool{"*": true, "INSERT": true, "UPDATE": true, "DELETE": true}

func bindingDesc(b *pgBinding) string {
	var fs []string
	for _, f := range b.filters {
		fs = append(fs, fmt.Sprintf("{%q, %q, %q, %t}", f.Column, f.Op, f.Value, f.Negate))
	}
	table := b.table
	if table == "" {
		table = "*"
	}
	return fmt.Sprintf("[event: %s, schema: %s, table: %s, filters: [%s], select: nil]", b.event, b.schema, table, strings.Join(fs, ", "))
}

// subscribePG creates the subscriptions of a channel. It returns when they
// exist in the database, or with the first error. Rows written after it returns
// are delivered.
func (ch *Channel) subscribePG(ctx context.Context, wait bool) (string, error) {
	t := ch.t
	w := t.ensureCDC()
	if w == nil {
		return "Realtime is shutting down", errNotConnected
	}
	ch.cdc = w
	defer w.release()
	var firstMsg string
	var firstErr error
	note := func(msg string, err error) {
		if firstErr == nil {
			firstMsg, firstErr = msg, err
		}
	}
	valid := make([]*pgBinding, 0, len(ch.bindings))
	for _, b := range ch.bindings {
		if !validEvents[b.event] || b.schema == "" {
			note("Unable to subscribe to changes with given parameters. Please check Realtime is enabled for the given connect parameters: "+bindingDesc(b), errors.New("bad binding"))
			continue
		}
		fs, err := parseFilters(b.filter)
		if err != nil {
			note("Unable to subscribe to changes with given parameters. An exception happened so please check your connect parameters: "+bindingDesc(b)+". Exception: "+err.Error(), err)
			continue
		}
		b.filters = fs
		valid = append(valid, b)
	}
	// Routes first: a change that arrives right after the insert must find its channel.
	w.routesMu.Lock()
	for _, b := range valid {
		w.routes[b.subID] = b
	}
	w.routesMu.Unlock()

	cl := ch.cl.Load()
	err := w.call(ctx, func(ctx context.Context, conn *pgx.Conn) error {
		for _, b := range valid {
			if msg, err := insertSubscription(ctx, conn, b, cl); err != nil {
				if isConnErr(err) {
					return err
				}
				note(msg, err)
			}
		}
		return nil
	})
	if err != nil {
		note("Unable to subscribe to changes with given parameters: "+err.Error(), err)
	}
	return firstMsg, firstErr
}

// insertSubscription adds the rows of one binding (one per table).
func insertSubscription(ctx context.Context, conn *pgx.Conn, b *pgBinding, cl *claims) (string, error) {
	tables := []string{b.table}
	if b.table == "" || b.table == "*" {
		tables = nil
		rows, err := conn.Query(ctx, `select tablename::text from pg_publication_tables where pubname = $1 and schemaname = $2`, publication, b.schema)
		if err != nil {
			return "", err
		}
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				tables = append(tables, n)
			}
		}
		rows.Close()
	}
	notEnabled := "Unable to subscribe to changes with given parameters. Please check Realtime is enabled for the given connect parameters: " + bindingDesc(b)
	if len(tables) == 0 {
		return notEnabled, &subError{"not published"}
	}
	fj, _ := json.Marshal(b.filters)
	if len(b.filters) == 0 {
		fj = []byte("[]")
	}
	var sel any
	if len(b.selected) > 0 {
		sel = b.selected
	}
	for _, tb := range tables {
		var pub bool
		if err := conn.QueryRow(ctx, `select exists(select 1 from pg_publication_tables where pubname = $1 and schemaname = $2 and tablename = $3)`,
			publication, b.schema, tb).Scan(&pub); err != nil {
			return "", err
		}
		if !pub {
			return notEnabled, &subError{"not published"}
		}
		_, err := conn.Exec(ctx, `insert into realtime.subscription (subscription_id, entity, filters, claims, action_filter, selected_columns)
			values ($1::uuid, format('%I.%I', $2::text, $3::text)::regclass,
				coalesce((select array_agg(row(f->>'c', (f->>'o')::realtime.equality_op, f->>'v', coalesce((f->>'n')::boolean, false))::realtime.user_defined_filter)
					from jsonb_array_elements($4::jsonb) f), '{}'::realtime.user_defined_filter[]),
				$5::jsonb, $6, $7::text[])`,
			b.subID, b.schema, tb, string(fj), string(cl.Raw), b.event, sel)
		if err != nil {
			if isConnErr(err) {
				return "", err
			}
			msg := "Unable to subscribe to changes with given parameters. An exception happened so please check your connect parameters: " + bindingDesc(b)
			var pe *pgconn.PgError
			if errors.As(err, &pe) {
				msg += fmt.Sprintf(". Exception: ERROR %s %s", pe.Code, pe.Message)
			}
			return msg, err
		}
	}
	return "", nil
}

// unsubscribePG drops the routes and rows of a channel.
func (t *Tenant) unsubscribePG(ch *Channel) {
	w := ch.cdc
	if w == nil {
		return
	}
	ids := make([]string, 0, len(ch.bindings))
	w.routesMu.Lock()
	for _, b := range ch.bindings {
		delete(w.routes, b.subID)
		ids = append(ids, b.subID)
	}
	w.routesMu.Unlock()
	w.armIdle()
	// Fire and forget: when the worker stops, it removes the rows itself.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = w.call(ctx, func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, `delete from realtime.subscription where subscription_id = any($1::uuid[])`, ids)
			return err
		})
	}()
}

// updateClaimsPG stores a refreshed token's claims: RLS runs with them from now on.
func (t *Tenant) updateClaimsPG(ch *Channel, cl *claims) {
	w := ch.cdc
	if w == nil {
		return
	}
	ids := make([]string, 0, len(ch.bindings))
	for _, b := range ch.bindings {
		ids = append(ids, b.subID)
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := w.call(ctx, func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, `update realtime.subscription set claims = $1::jsonb where subscription_id = any($2::uuid[])`, string(cl.Raw), ids)
			return err
		})
		if err != nil {
			t.log().Warn("realtime: claims update failed", "err", err)
		}
	}()
}
