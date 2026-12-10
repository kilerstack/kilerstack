// Package migrate applies SQL migration files to a project database
// (kilerstack db push) and moves a Supabase cloud database into a project
// (kilerstack db import).
package migrate

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kilerstack/kilerstack/internal/pg"
)

// pushLockKey orders concurrent pushes to one database.
const pushLockKey int64 = 0x67625f70757368 // "gb_push"

// StatementError is one statement that failed.
type StatementError struct {
	Index     int    `json:"index"` // 1-based position in the file
	Statement string `json:"statement"`
	Error     string `json:"error"`
}

// FileResult reports one file.
type FileResult struct {
	Version string `json:"version"`
	Name    string `json:"name"`
	// Status: applied, already_applied, would_apply (dry run, no errors),
	// has_errors (dry run) or failed.
	Status     string           `json:"status"`
	Statements int              `json:"statements"`
	Skipped    []string         `json:"skipped,omitempty"` // statements that were skipped, with the reason
	Notes      []string         `json:"notes,omitempty"`
	Errors     []StatementError `json:"errors,omitempty"`
}

// PushResult is the outcome of Push.
type PushResult struct {
	DryRun         bool         `json:"dry_run"`
	Files          []FileResult `json:"files"`
	Applied        int          `json:"applied"`
	AlreadyApplied int          `json:"already_applied"`
	Failed         int          `json:"failed"`
	Warnings       []string     `json:"warnings,omitempty"`
	// RemoteOnly lists versions that are applied on the server but have no
	// file in this push (drift: the local history is missing them).
	RemoteOnly []string `json:"remote_only,omitempty"`
}

// PushOptions tunes Push.
type PushOptions struct {
	// DryRun runs every pending file in one transaction, collects all
	// statement errors (a savepoint guards each statement) and rolls back.
	DryRun bool
	// IncludeAll applies pending files whose version is older than the
	// newest applied version. Without it Push refuses them, as the
	// Supabase CLI does.
	IncludeAll bool
}

// OutOfOrderError means pending files are older than the newest applied
// version. Nothing was applied.
type OutOfOrderError struct {
	Files  []string // file names
	Newest string   // newest applied version
}

func (e *OutOfOrderError) Error() string {
	return fmt.Sprintf("found local migration files to be inserted before the last migration on the server (%s): %s. "+
		"Rerun with --include-all (include_all) to apply them", e.Newest, strings.Join(e.Files, ", "))
}

var digitsRe = regexp.MustCompile(`^[0-9]+$`)

// cmpVersion compares two digit-only versions by number.
func cmpVersion(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

// checkOrder returns the pending versions older than the newest applied
// one, the newest applied version, and the applied versions that are not
// in versions. Only digit versions take part in the order check; a file
// named complete_scheme.sql has no place in the timeline.
func checkOrder(applied map[string]bool, versions []string) (older []string, newest string, remoteOnly []string) {
	local := map[string]bool{}
	for _, v := range versions {
		local[v] = true
	}
	for v := range applied {
		if digitsRe.MatchString(v) && (newest == "" || cmpVersion(v, newest) > 0) {
			newest = v
		}
		if !local[v] {
			remoteOnly = append(remoteOnly, v)
		}
	}
	sort.Slice(remoteOnly, func(i, j int) bool {
		di, dj := digitsRe.MatchString(remoteOnly[i]), digitsRe.MatchString(remoteOnly[j])
		if di && dj {
			return cmpVersion(remoteOnly[i], remoteOnly[j]) < 0
		}
		if di != dj {
			return di
		}
		return remoteOnly[i] < remoteOnly[j]
	})
	if newest == "" {
		return nil, "", remoteOnly
	}
	for _, v := range versions {
		if !applied[v] && digitsRe.MatchString(v) && cmpVersion(v, newest) < 0 {
			older = append(older, v)
		}
	}
	return older, newest, remoteOnly
}

// Push applies the files that schema_migrations does not list yet, in the
// given order. Every file runs in its own transaction and is recorded in
// supabase_migrations.schema_migrations in the same transaction, in the format
// of the Supabase CLI (version, name, statements). It stops at the first file
// that fails; earlier files stay applied.
//
// conn must be a superuser connection to the project database dbName.
// Statements run as role postgres with the search_path of the Supabase
// "postgres" role, as the Supabase CLI does.
func Push(ctx context.Context, conn *pgx.Conn, dbName string, files []File, opt PushOptions) (*PushResult, error) {
	res := &PushResult{DryRun: opt.DryRun}
	type item struct {
		f       File
		version string
		name    string
	}
	items := make([]item, 0, len(files))
	seen := map[string]string{}
	for _, f := range files {
		if strings.TrimSpace(f.Name) == "" {
			return nil, errors.New("a migration file has no name")
		}
		v, n := versionAndName(f.Name)
		if other, dup := seen[v]; dup {
			return nil, fmt.Errorf("files %q and %q share version %q; schema_migrations needs a unique version (rename one of them)", other, f.Name, v)
		}
		seen[v] = f.Name
		items = append(items, item{f, v, n})
	}

	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1)`, pushLockKey); err != nil {
		return nil, fmt.Errorf("lock: %w", err)
	}
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), `select pg_advisory_unlock($1)`, pushLockKey) }()

	if err := ensureHistory(ctx, conn); err != nil {
		return nil, err
	}
	applied, err := appliedVersions(ctx, conn)
	if err != nil {
		return nil, err
	}
	versions := make([]string, len(items))
	nameOf := map[string]string{}
	for i, it := range items {
		versions[i] = it.version
		nameOf[it.version] = it.f.Name
	}
	older, newest, remoteOnly := checkOrder(applied, versions)
	if len(older) > 0 && !opt.IncludeAll {
		e := &OutOfOrderError{Newest: newest}
		for _, v := range older {
			e.Files = append(e.Files, nameOf[v])
		}
		return nil, e
	}
	res.RemoteOnly = remoteOnly
	for _, v := range remoteOnly {
		res.Warnings = append(res.Warnings, "version "+v+" is applied on the server but has no local file")
	}
	for _, v := range older {
		res.Warnings = append(res.Warnings, nameOf[v]+": older than the newest applied version "+newest+", applied because of --include-all")
	}

	var dry pgx.Tx // one transaction for the whole dry run
	if opt.DryRun {
		if dry, err = conn.Begin(ctx); err != nil {
			return nil, err
		}
		defer dry.Rollback(context.WithoutCancel(ctx))
	}

	ownerFixed := false
	for _, it := range items {
		fr := FileResult{Version: it.version, Name: it.f.Name}
		if applied[it.version] {
			fr.Status = "already_applied"
			res.AlreadyApplied++
			res.Files = append(res.Files, fr)
			continue
		}
		stmts, skipped, notes := prepare(it.f.SQL)
		fr.Statements = len(stmts)
		fr.Skipped, fr.Notes = skipped, notes

		if !ownerFixed {
			// Project DBs are cloned by supabase_admin, so the owner is wrong
			// and role postgres could not create objects in schema public.
			if err := ensureOwner(ctx, conn, dbName); err != nil {
				return nil, err
			}
			ownerFixed = true
		}

		if opt.DryRun {
			var elevated []string
			fr.Errors, elevated = dryRunFile(ctx, dry, stmts)
			fr.Notes = append(fr.Notes, elevated...)
			if len(fr.Errors) > 0 {
				fr.Status = "has_errors"
				res.Failed++
			} else {
				fr.Status = "would_apply"
				res.Applied++
				// Record the version so that later files see a consistent state.
				if _, err := dry.Exec(ctx, recordSQL, it.version, it.name, stmts); err != nil {
					return nil, fmt.Errorf("record %s: %w", it.f.Name, err)
				}
			}
			res.Files = append(res.Files, fr)
			continue
		}

		elevated, serr := applyFile(ctx, conn, it.version, it.name, stmts)
		fr.Notes = append(fr.Notes, elevated...)
		if serr != nil {
			fr.Status = "failed"
			fr.Errors = []StatementError{*serr}
			res.Failed++
			res.Files = append(res.Files, fr)
			break
		}
		fr.Status = "applied"
		res.Applied++
		res.Files = append(res.Files, fr)
	}
	for _, f := range res.Files {
		for _, s := range f.Skipped {
			res.Warnings = append(res.Warnings, f.Name+": skipped "+s)
		}
		for _, n := range f.Notes {
			res.Warnings = append(res.Warnings, f.Name+": "+n)
		}
	}
	if !opt.DryRun && res.Applied > 0 {
		if _, err := conn.Exec(ctx, `notify pgrst, 'reload schema'`); err != nil {
			return res, fmt.Errorf("notify pgrst: %w", err)
		}
	}
	return res, nil
}

const recordSQL = `insert into supabase_migrations.schema_migrations (version, name, statements) values ($1, $2, $3)`

// prepare splits a file and removes what must not run: transaction control
// (kilerstack wraps the file itself) and skipped extensions.
func prepare(sql string) (stmts, skipped, notes []string) {
	for _, s := range Split(sql) {
		if isTxControl(s) {
			continue
		}
		if skip, why := SkipStatement(s); skip {
			skipped = append(skipped, fmt.Sprintf("%s (%s)", oneLine(s, 80), why))
			continue
		}
		s, note := rewriteStatement(s)
		if note != "" {
			notes = append(notes, note)
		}
		stmts = append(stmts, s)
	}
	return stmts, skipped, notes
}

func ensureHistory(ctx context.Context, conn *pgx.Conn) error {
	_, err := conn.Exec(ctx, `
create schema if not exists supabase_migrations;
create table if not exists supabase_migrations.schema_migrations (
  version    text not null primary key,
  statements text[],
  name       text
);
grant usage on schema supabase_migrations to postgres;
grant all on all tables in schema supabase_migrations to postgres;`)
	if err != nil {
		return fmt.Errorf("schema_migrations: %w", err)
	}
	return nil
}

func appliedVersions(ctx context.Context, conn *pgx.Conn) (map[string]bool, error) {
	rows, err := conn.Query(ctx, `select version from supabase_migrations.schema_migrations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out[v] = true
	}
	return out, rows.Err()
}

func ensureOwner(ctx context.Context, conn *pgx.Conn, db string) error {
	var owner string
	if err := conn.QueryRow(ctx, `select pg_get_userbyid(datdba) from pg_database where datname = $1`, db).Scan(&owner); err != nil {
		return err
	}
	if owner == "postgres" {
		return nil
	}
	_, err := conn.Exec(ctx, "alter database "+pg.QuoteIdent(db)+" owner to postgres")
	return err
}

// session settings that the Supabase CLI connection has.
const sessionSetup = `set local role postgres; set local search_path = "$user", public, extensions`

func applyFile(ctx context.Context, conn *pgx.Conn, version, name string, stmts []string) (notes []string, serr *StatementError) {
	// Fast path: the whole file in one round trip. If it fails, the second
	// pass runs statement by statement to find the one that broke.
	if err := applyOnce(ctx, conn, version, name, stmts); err == nil {
		return nil, nil
	}
	return applyStepwise(ctx, conn, version, name, stmts)
}

func applyOnce(ctx context.Context, conn *pgx.Conn, version, name string, stmts []string) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, sessionSetup); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, joinStatements(stmts)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, recordSQL, version, name, stmts); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// joinStatements sends many statements in one simple-protocol message. The
// semicolon goes on its own line, so a trailing -- comment cannot swallow it.
func joinStatements(stmts []string) string {
	return strings.Join(stmts, "\n;\n") + "\n;"
}

func applyStepwise(ctx context.Context, conn *pgx.Conn, version, name string, stmts []string) (notes []string, serr *StatementError) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, &StatementError{Error: err.Error()}
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, sessionSetup); err != nil {
		return nil, &StatementError{Error: err.Error()}
	}
	for i, s := range stmts {
		elevated, err := execStmt(ctx, tx, s)
		if err != nil {
			return notes, &StatementError{Index: i + 1, Statement: oneLine(s, 300), Error: pgMessage(err)}
		}
		if elevated {
			notes = append(notes, elevatedNote(i+1, s))
		}
	}
	// The history row belongs to the migration: the owner is the role that ran it.
	if _, err := tx.Exec(ctx, recordSQL, version, name, stmts); err != nil {
		return notes, &StatementError{Statement: "record in supabase_migrations.schema_migrations", Error: pgMessage(err)}
	}
	if err := tx.Commit(ctx); err != nil {
		return notes, &StatementError{Error: "commit: " + pgMessage(err)}
	}
	return notes, nil
}

func elevatedNote(index int, stmt string) string {
	return fmt.Sprintf("statement %d ran as supabase_admin (role postgres lacked the privilege): %s", index, oneLine(stmt, 80))
}

// execStmt runs one statement inside a savepoint. When role postgres lacks
// the privilege (SQLSTATE 42501, for example a policy on a table that
// supabase_storage_admin owns), it runs the statement once more as
// supabase_admin. On failure the transaction stays usable: the savepoint is
// rolled back.
func execStmt(ctx context.Context, tx pgx.Tx, stmt string) (elevated bool, err error) {
	if _, err := tx.Exec(ctx, "savepoint gb_s"); err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, stmt)
	if err == nil {
		_, err = tx.Exec(ctx, "release savepoint gb_s")
		return false, err
	}
	orig := err
	if _, rerr := tx.Exec(ctx, "rollback to savepoint gb_s"); rerr != nil {
		return false, rerr
	}
	var pe *pgconn.PgError
	if errors.As(orig, &pe) && pe.Code == "42501" {
		if _, e := tx.Exec(ctx, "set local role supabase_admin"); e == nil {
			_, e = tx.Exec(ctx, stmt)
			if e == nil {
				if _, e = tx.Exec(ctx, "set local role postgres"); e == nil {
					_, e = tx.Exec(ctx, "release savepoint gb_s")
				}
				return true, e
			}
			// The retry failed too: undo it and report the first error.
			if _, rerr := tx.Exec(ctx, "rollback to savepoint gb_s"); rerr != nil {
				return false, rerr
			}
		}
	}
	if _, rerr := tx.Exec(ctx, "release savepoint gb_s"); rerr != nil {
		return false, rerr
	}
	return false, orig
}

// dryRunFile runs statements inside the open dry-run transaction with a
// savepoint per statement and returns every error.
func dryRunFile(ctx context.Context, tx pgx.Tx, stmts []string) (errs []StatementError, notes []string) {
	if _, err := tx.Exec(ctx, sessionSetup); err != nil {
		return []StatementError{{Error: err.Error()}}, nil
	}
	// Fast path: the whole file at once, inside a savepoint.
	if _, err := tx.Exec(ctx, "savepoint gb_file"); err != nil {
		return []StatementError{{Error: err.Error()}}, nil
	}
	if _, err := tx.Exec(ctx, joinStatements(stmts)); err == nil {
		if _, err := tx.Exec(ctx, "release savepoint gb_file"); err != nil {
			return []StatementError{{Error: err.Error()}}, nil
		}
		return nil, nil
	}
	if _, err := tx.Exec(ctx, "rollback to savepoint gb_file"); err != nil {
		return []StatementError{{Error: "rollback to savepoint: " + err.Error()}}, nil
	}
	// Slow path: statement by statement, to list every error.
	for i, s := range stmts {
		elevated, err := execStmt(ctx, tx, s)
		if elevated {
			notes = append(notes, elevatedNote(i+1, s))
		}
		if err != nil {
			errs = append(errs, StatementError{Index: i + 1, Statement: oneLine(s, 300), Error: pgMessage(err)})
		}
	}
	return errs, notes
}

func pgMessage(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		msg := pe.Message
		if pe.Detail != "" {
			msg += " (" + pe.Detail + ")"
		}
		if pe.Hint != "" {
			msg += " hint: " + pe.Hint
		}
		return fmt.Sprintf("%s [%s]", msg, pe.Code)
	}
	return err.Error()
}

var spaceRe = regexp.MustCompile(`\s+`)

// oneLine collapses whitespace and cuts the text to max runes.
func oneLine(s string, max int) string {
	s = strings.TrimSpace(spaceRe.ReplaceAllString(stripLeadingComments(s), " "))
	r := []rune(s)
	if len(r) > max {
		return string(r[:max]) + "..."
	}
	return s
}
