package plugin

// SQL that a plugin wrote runs here, always as the plugin login: migrations,
// sql/uninstall.sql, the health check and the settings table.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/migrate"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

const (
	migrationTimeout = 5 * time.Minute
	healthTimeout    = 10 * time.Second
)

// txControl are statements that would end the transaction a file runs in.
var txControl = []string{"begin", "start", "commit", "end", "rollback", "abort", "savepoint", "release", "prepare"}

// firstWord is the first keyword of a statement, lower case, after comments.
func firstWord(stmt string) string {
	s := strings.TrimSpace(stmt)
	for {
		switch {
		case strings.HasPrefix(s, "--"):
			if i := strings.IndexByte(s, '\n'); i >= 0 {
				s = strings.TrimSpace(s[i+1:])
				continue
			}
			return ""
		case strings.HasPrefix(s, "/*"):
			if i := strings.Index(s, "*/"); i >= 0 {
				s = strings.TrimSpace(s[i+2:])
				continue
			}
			return ""
		}
		break
	}
	end := strings.IndexFunc(s, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') })
	if end < 0 {
		end = len(s)
	}
	return strings.ToLower(s[:end])
}

// splitMigration cuts a file into statements and refuses transaction control.
func splitMigration(file, sql string) ([]string, error) {
	stmts := migrate.Split(sql)
	for i, s := range stmts {
		w := firstWord(s)
		for _, tc := range txControl {
			if w == tc {
				return nil, fmt.Errorf("%s: statement %d: %s is not allowed: each file runs in one transaction", file, i+1, strings.ToUpper(w))
			}
		}
	}
	return stmts, nil
}

// runFiles runs migration files as the plugin login. oneTx false: each file
// in its own transaction (install); true: all files in one (update), so a
// failed update leaves the database as it was. It returns the files that
// were committed.
func runFiles(ctx context.Context, conn *pgx.Conn, files []Migration, oneTx bool) ([]Migration, error) {
	var done []Migration
	run := func(tx pgx.Tx, f Migration) error {
		stmts, err := splitMigration(f.File, f.SQL)
		if err != nil {
			return err
		}
		for i, s := range stmts {
			if _, err := tx.Exec(ctx, s); err != nil {
				return fmt.Errorf("sql/%s: statement %d: %w", f.File, i+1, err)
			}
		}
		return nil
	}
	if oneTx {
		if len(files) == 0 {
			return nil, nil
		}
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			for _, f := range files {
				if err := run(tx, f); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return files, nil
	}
	for _, f := range files {
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return run(tx, f) }); err != nil {
			return done, err
		}
		done = append(done, f)
	}
	return done, nil
}

// runUninstall runs sql/uninstall.sql as the plugin login in one transaction.
func runUninstall(ctx context.Context, conn *pgx.Conn, sql string) error {
	_, err := runFiles(ctx, conn, []Migration{{File: "uninstall.sql", SQL: sql}}, true)
	return err
}

// syncSettings writes the settings into plugin_<_id>._settings and keeps
// plugin_<_id>.setting(key) in place, as the plugin login.
func syncSettings(ctx context.Context, conn *pgx.Conn, id string, values map[string]any) error {
	schema := pg.QuoteIdent(SchemaName(id))
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for _, q := range []string{
			"create table if not exists " + schema + "._settings (key text primary key, value text)",
			"create or replace function " + schema + ".setting(k text) returns text language sql stable as $$ select value from " +
				schema + "._settings where key = k $$",
			"delete from " + schema + "._settings",
		} {
			if _, err := tx.Exec(ctx, q); err != nil {
				return fmt.Errorf("settings table: %w", err)
			}
		}
		for k, v := range values {
			if _, err := tx.Exec(ctx, "insert into "+schema+"._settings (key, value) values ($1, $2)", k, ValueText(v)); err != nil {
				return fmt.Errorf("settings table: %w", err)
			}
		}
		return nil
	})
}

// runHealth runs the health SQL as the plugin login in a read-only
// transaction. One statement whose first column is true means healthy.
func runHealth(ctx context.Context, conn *pgx.Conn, sql string) error {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, "set local statement_timeout = "+fmt.Sprint(healthTimeout.Milliseconds())); err != nil {
		return err
	}
	stmts := migrate.Split(sql)
	if len(stmts) != 1 {
		return errors.New("the health check must be one select statement")
	}
	var ok *bool
	if err := tx.QueryRow(ctx, stmts[0]).Scan(&ok); err != nil {
		return err
	}
	if ok == nil || !*ok {
		return errors.New("the health check returned false")
	}
	return nil
}

// withLogin opens a connection as the plugin login and runs f on it.
func (s *Service) withLogin(ctx context.Context, p *project.Project, id string, timeout time.Duration, f func(*pgx.Conn) error) error {
	conn, err := connectAs(ctx, s.m.Cfg, p, id, timeout)
	if err != nil {
		return fmt.Errorf("connect as the plugin login: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	return f(conn)
}

// withAdmin runs f in a superuser transaction on the project database.
func (s *Service) withAdmin(ctx context.Context, p *project.Project, f func(pgx.Tx) error) error {
	conn, err := s.m.AdminConn(ctx, p.DBName)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	return pgx.BeginFunc(ctx, conn, f)
}
