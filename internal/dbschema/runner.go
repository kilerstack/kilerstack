package dbschema

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/pg"
)

// advisoryKey is the pg advisory lock that orders template writes across
// processes (serve and CLI can run at the same time).
const advisoryKey int64 = 0x67726f77626173 // "growbas"

// Runner applies registered migrations. All writes to the template DB, and
// CREATE DATABASE ... TEMPLATE, must run inside WithLock.
type Runner struct {
	Meta *pgxpool.Pool
	// DSN returns a superuser DSN for a database name.
	DSN func(db string) string
	Log *slog.Logger

	mu sync.Mutex
}

// NewRunner builds a runner.
func NewRunner(meta *pgxpool.Pool, dsn func(db string) string, log *slog.Logger) *Runner {
	return &Runner{Meta: meta, DSN: dsn, Log: log}
}

// WithLock runs fn while holding the in-process mutex and the cluster-wide
// advisory lock. Do not call WithLock from inside fn.
func (r *Runner) WithLock(ctx context.Context, fn func(ctx context.Context) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	conn, err := r.Meta.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1)`, advisoryKey); err != nil {
		conn.Release()
		return fmt.Errorf("lock: %w", err)
	}
	ferr := fn(ctx)
	// Unlock with a fresh context: ctx may be cancelled by now.
	if _, uerr := conn.Exec(context.WithoutCancel(ctx), `select pg_advisory_unlock($1)`, advisoryKey); uerr != nil {
		conn.Hijack().Close(context.WithoutCancel(ctx)) // closing the session drops the lock
	} else {
		conn.Release()
	}
	return ferr
}

// EnsureTracking creates the bookkeeping tables in the meta DB.
// Call it inside WithLock.
func (r *Runner) EnsureTracking(ctx context.Context) error {
	_, err := r.Meta.Exec(ctx, names.Current().Rewrite(`
create table if not exists kilerstack_migrations (
  id text primary key,
  target text not null,
  checksum text not null,
  applied_at timestamptz not null default now()
);
create table if not exists project_migrations (
  ref text not null,
  id text not null,
  applied_at timestamptz not null default now(),
  primary key (ref, id)
);`))
	return err
}

// ApplyMeta applies pending Meta migrations. Call it inside WithLock.
func (r *Runner) ApplyMeta(ctx context.Context) error {
	done, err := r.appliedIDs(ctx, Meta)
	if err != nil {
		return err
	}
	for _, m := range List(Meta) {
		if done[m.ID] {
			continue
		}
		tx, err := r.Meta.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, m.SQL); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("meta migration %s: %w", m.ID, err)
		}
		if _, err := tx.Exec(ctx, names.Current().Rewrite(`insert into kilerstack_migrations(id,target,checksum) values($1,$2,$3)`),
			m.ID, string(Meta), sum(m.SQL)); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		r.Log.Info("meta migration applied", "id", m.ID)
	}
	return nil
}

// ResetTemplateRecords forgets applied template migrations. Use it right
// after the template DB is recreated. Call it inside WithLock.
func (r *Runner) ResetTemplateRecords(ctx context.Context) error {
	_, err := r.Meta.Exec(ctx, names.Current().Rewrite(`delete from kilerstack_migrations where target = 'template'`))
	return err
}

// ApplyTemplate applies pending Template migrations to the template DB.
// The connection is closed before it returns. Call it inside WithLock.
func (r *Runner) ApplyTemplate(ctx context.Context, templateDB string) error {
	done, err := r.appliedIDs(ctx, Template)
	if err != nil {
		return err
	}
	var todo []Migration
	for _, m := range List(Template) {
		if !done[m.ID] {
			todo = append(todo, m)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	conn, err := pg.Connect(ctx, r.DSN(templateDB))
	if err != nil {
		return fmt.Errorf("connect template: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	for _, m := range todo {
		if err := execTx(ctx, conn, m.SQL); err != nil {
			return fmt.Errorf("template migration %s: %w", m.ID, err)
		}
		if _, err := r.Meta.Exec(ctx, names.Current().Rewrite(`insert into kilerstack_migrations(id,target,checksum) values($1,$2,$3)
			on conflict (id) do nothing`), m.ID, string(Template), sum(m.SQL)); err != nil {
			return err
		}
		r.Log.Info("template migration applied", "id", m.ID)
	}
	return nil
}

// ApplyProjects applies pending Template migrations to every project DB.
// A failing project is logged and reported in the returned error; the others
// still run. Call it inside WithLock.
func (r *Runner) ApplyProjects(ctx context.Context) error {
	rows, err := r.Meta.Query(ctx, `select ref, db_name from projects order by created_at`)
	if err != nil {
		return err
	}
	type pr struct{ ref, db string }
	var projects []pr
	for rows.Next() {
		var p pr
		if err := rows.Scan(&p.ref, &p.db); err != nil {
			rows.Close()
			return err
		}
		projects = append(projects, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, p := range projects {
		if err := r.applyProject(ctx, p.ref, p.db); err != nil {
			r.Log.Error("project migration failed", "ref", p.ref, "err", err)
			errs = append(errs, fmt.Errorf("project %s: %w", p.ref, err))
		}
	}
	return errors.Join(errs...)
}

func (r *Runner) applyProject(ctx context.Context, ref, db string) error {
	have := map[string]bool{}
	rows, err := r.Meta.Query(ctx, `select id from project_migrations where ref = $1`, ref)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		have[id] = true
	}
	rows.Close()
	tmplDone, err := r.appliedIDs(ctx, Template)
	if err != nil {
		return err
	}
	var todo []Migration
	for _, m := range List(Template) {
		if tmplDone[m.ID] && !have[m.ID] {
			todo = append(todo, m)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	conn, err := pg.Connect(ctx, r.DSN(db))
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	for _, m := range todo {
		if err := execTx(ctx, conn, m.SQL); err != nil {
			return fmt.Errorf("migration %s: %w", m.ID, err)
		}
		if _, err := r.Meta.Exec(ctx, `insert into project_migrations(ref,id) values($1,$2) on conflict do nothing`, ref, m.ID); err != nil {
			return err
		}
		r.Log.Info("project migration applied", "ref", ref, "id", m.ID)
	}
	return nil
}

// RecordProject marks every applied template migration as applied for a new
// project. Call it inside WithLock, in the same critical section that ran
// CREATE DATABASE ... TEMPLATE.
func (r *Runner) RecordProject(ctx context.Context, ref string) error {
	_, err := r.Meta.Exec(ctx, names.Current().Rewrite(`insert into project_migrations(ref,id)
		select $1, id from kilerstack_migrations where target = 'template' on conflict do nothing`), ref)
	return err
}

// ForgetProject drops the migration records of a deleted project.
func (r *Runner) ForgetProject(ctx context.Context, ref string) error {
	_, err := r.Meta.Exec(ctx, `delete from project_migrations where ref = $1`, ref)
	return err
}

func (r *Runner) appliedIDs(ctx context.Context, t Target) (map[string]bool, error) {
	rows, err := r.Meta.Query(ctx, names.Current().Rewrite(`select id, checksum from kilerstack_migrations where target = $1`), string(t))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reg := map[string]string{}
	for _, m := range List(t) {
		reg[m.ID] = sum(m.SQL)
	}
	out := map[string]bool{}
	for rows.Next() {
		var id, cs string
		if err := rows.Scan(&id, &cs); err != nil {
			return nil, err
		}
		out[id] = true
		if want, ok := reg[id]; ok && want != cs {
			r.Log.Warn("registered migration changed after it was applied; add a new ID instead", "id", id)
		}
	}
	return out, rows.Err()
}

// execTx runs a (multi-statement) script in one transaction.
func execTx(ctx context.Context, conn *pgx.Conn, sql string) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	// No arguments: pgx uses the simple protocol, so many statements are fine.
	if _, err := tx.Exec(ctx, sql); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

func sum(s string) string {
	h := sha256.Sum256([]byte(strings.TrimSpace(s)))
	return hex.EncodeToString(h[:8])
}
