package builtin

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed sql/realtime_schema.sql
var schemaSQL string

//go:embed sql/kilerstack_ext.sql
var extSQL string

// schemaVersion is the newest Elixir migration the embedded schema stands for.
const schemaVersion = "20261111120000"

// notifyChannel is the NOTIFY channel of realtime.messages inserts.
const notifyChannel = "kilerstack_realtime"

// EnsureSchema makes sure the realtime schema of a project database is ready:
// the Elixir-compatible objects and the NOTIFY trigger. It is idempotent and
// cheap when everything is in place. conn must be supabase_admin on the project
// database. The day partitions of realtime.messages are created later, when a
// tenant becomes active (EnsurePartitions): a project nobody connects to keeps
// no partition tables, so pg_restore --clean of its backup works.
func EnsureSchema(ctx context.Context, conn *pgx.Conn) error {
	var have bool
	err := conn.QueryRow(ctx, `select to_regclass('realtime.schema_migrations') is not null
		and to_regclass('realtime.subscription') is not null
		and to_regclass('realtime.messages') is not null
		and to_regprocedure('realtime.list_changes_sync(name,name,integer,integer)') is not null`).Scan(&have)
	if err != nil {
		return err
	}
	if have {
		err = conn.QueryRow(ctx, `select exists(select 1 from realtime.schema_migrations where version = $1::bigint)`, schemaVersion).Scan(&have)
		if err != nil {
			return err
		}
	}
	if !have {
		// One transaction; the functions refer to tables created later in the file.
		sql := "set local check_function_bodies = off;\n" + schemaSQL
		if err := inTx(ctx, conn, sql); err != nil {
			return fmt.Errorf("install realtime schema: %w", err)
		}
	}
	var ext bool
	if err := conn.QueryRow(ctx, `select to_regprocedure('realtime.kilerstack_notify_message()') is not null
		and exists(select 1 from pg_trigger where tgname = 'kilerstack_notify_message' and tgrelid = 'realtime.messages'::regclass)`).Scan(&ext); err != nil {
		return err
	}
	if !ext {
		if err := inTx(ctx, conn, extSQL); err != nil {
			return fmt.Errorf("install realtime notify trigger: %w", err)
		}
	}
	return nil
}

// inTx runs a multi-statement script in one transaction (simple protocol).
func inTx(ctx context.Context, conn *pgx.Conn, sql string) error {
	// One installer at a time: concurrent create-or-replace of a function fails.
	_, err := conn.Exec(ctx, "begin;\nselect pg_advisory_xact_lock(hashtext('kilerstack/realtime/schema'));\n"+sql+"\ncommit;")
	if err != nil {
		_, _ = conn.Exec(context.WithoutCancel(ctx), "rollback")
	}
	return err
}

// EnsurePartitions creates the daily partitions of realtime.messages: from
// yesterday to three days ahead, like the Elixir server. Private channels
// insert probe rows into the partition of "today".
func EnsurePartitions(ctx context.Context, conn *pgx.Conn) error {
	day := time.Now().UTC().Truncate(24 * time.Hour)
	for i := -1; i <= 3; i++ {
		d := day.AddDate(0, 0, i)
		name := "messages_" + d.Format("2006_01_02")
		sql := fmt.Sprintf(`create table if not exists realtime.%s partition of realtime.messages for values from ('%s') to ('%s')`,
			name, d.Format("2006-01-02"), d.AddDate(0, 0, 1).Format("2006-01-02"))
		if _, err := conn.Exec(ctx, sql); err != nil {
			// A concurrent creator (the Elixir server) wins the race: fine.
			var pe *pgconn.PgError
			if errors.As(err, &pe) && (pe.Code == "42P07" || pe.Code == "23P01" || pe.Code == "42P17") {
				continue
			}
			return fmt.Errorf("partition %s: %w", name, err)
		}
	}
	// Drop partitions older than three days. Messages are transient.
	rows, err := conn.Query(ctx, `select c.relname from pg_inherits i join pg_class c on c.oid = i.inhrelid
		where i.inhparent = 'realtime.messages'::regclass and c.relname like 'messages\_%'`)
	if err != nil {
		return err
	}
	var old []string
	cutoff := "messages_" + day.AddDate(0, 0, -3).Format("2006_01_02")
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil && n < cutoff {
			old = append(old, n)
		}
	}
	rows.Close()
	for _, n := range old {
		if _, err := conn.Exec(ctx, "drop table if exists realtime."+pgIdent(n)); err != nil {
			return err
		}
	}
	return nil
}

func pgIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// tenantDB is a small pool of supabase_admin connections to the project database.
type tenantDB struct {
	t       *Tenant
	mu      sync.Mutex
	pool    *pgxpool.Pool
	partsAt time.Time  // last EnsurePartitions
	partsMu sync.Mutex // one creator at a time
}

// ensurePartitions makes sure realtime.messages has its day partitions. It
// does the work at most every 6 hours per tenant.
func (d *tenantDB) ensurePartitions(ctx context.Context) error {
	d.partsMu.Lock()
	defer d.partsMu.Unlock()
	if time.Since(d.partsAt) < 6*time.Hour {
		return nil
	}
	pool, err := d.get(ctx)
	if err != nil {
		return err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if err := EnsurePartitions(ctx, conn.Conn()); err != nil {
		return err
	}
	d.partsAt = time.Now()
	return nil
}

func newTenantDB(t *Tenant) *tenantDB { return &tenantDB{t: t} }

func (d *tenantDB) get(ctx context.Context) (*pgxpool.Pool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pool != nil {
		return d.pool, nil
	}
	cfg, err := pgxpool.ParseConfig(d.t.config().DSN)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 2
	cfg.MinConns = 0
	cfg.MaxConnIdleTime = 20 * time.Second
	cfg.ConnConfig.RuntimeParams["application_name"] = "kilerstack-realtime"
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	d.pool = p
	return p, nil
}

func (d *tenantDB) close() {
	d.mu.Lock()
	p := d.pool
	d.pool = nil
	d.mu.Unlock()
	if p != nil {
		p.Close()
	}
}

// connect opens a dedicated connection (replication poller, listener).
func (t *Tenant) connect(ctx context.Context, app string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(t.config().DSN)
	if err != nil {
		return nil, err
	}
	cfg.ConnectTimeout = 10 * time.Second
	cfg.RuntimeParams["application_name"] = app
	return pgx.ConnectConfig(ctx, cfg)
}

// authorize runs realtime.authorize for the token: which rights the role has
// on the topic (broadcast and presence, read and write). The RLS policies on
// realtime.messages decide.
func (d *tenantDB) authorize(ctx context.Context, cl *claims, name string) (policies, error) {
	pool, err := d.get(ctx)
	if err != nil {
		return policies{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// The check inserts probe rows into today's partition.
	if err := d.ensurePartitions(ctx); err != nil {
		return policies{}, err
	}
	var read, write []bool
	exts := []string{"broadcast", "presence"}
	err = pool.QueryRow(ctx, `select
			array(select coalesce(x, false) from unnest(a.read_allowed) with ordinality as t(x, n) order by n),
			array(select coalesce(x, false) from unnest(a.write_allowed) with ordinality as t(x, n) order by n)
		from realtime.authorize($1, $2, $3, $4, $5, $6, $7) a`,
		cl.Role, name, string(cl.Raw), cl.Sub, "{}", exts, exts).Scan(&read, &write)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && (pe.Code == "22023" || pe.Code == "42704") {
			return policies{}, nil // the role does not exist: no rights
		}
		return policies{}, err
	}
	get := func(a []bool, i int) bool { return i < len(a) && a[i] }
	return policies{bcastRead: get(read, 0), presRead: get(read, 1), bcastWrite: get(write, 0), presWrite: get(write, 1)}, nil
}
