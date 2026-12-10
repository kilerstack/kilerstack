package dbadmin

// POST /api/admin/projects/{ref}/sql/exec {sql, role, user_id, limit, run_id, rollback}
//
// The SQL editor of the panel runs here. The whole script runs in ONE
// transaction: BEGIN, SET LOCAL ROLE <role> with the JWT claims set LOCAL
// (set_config(..., true)), the statements, then COMMIT, or ROLLBACK when the
// caller asked for a dry run or a statement failed. Postgres never sees a
// half-applied script.
//
// Some statements cannot run inside a transaction block (VACUUM, CREATE INDEX
// CONCURRENTLY, COMMIT, ...). A script that holds one runs statement by
// statement (autocommit) like POST sql/run does. A rollback is not possible
// then, and the answer says so.
//
// Run as anon, authenticated or service_role is a test of RLS, not a
// security boundary: the editor is an admin tool and the connection belongs
// to a superuser. Scripts that switch the role with SET ROLE, RESET ROLE or
// SET SESSION AUTHORIZATION are refused up front. Other ways (set_config('role'),
// SET "role", a DO block) are caught by verifyRole after every statement: the
// script stops and the result of that statement is dropped, so a result never
// shows data of a role the reader did not pick.

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/cron"
	"github.com/kilerstack/kilerstack/internal/migrate"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Row limits of the editor. A limit below zero means "no limit", which still
// keeps at most MaxExecRows rows in memory.
const (
	NoLimit     = -1
	MaxExecRows = 50000
)

// ExecBody is the request of sql/exec.
type ExecBody struct {
	SQL      string `json:"sql"`
	Role     string `json:"role"`
	UserID   string `json:"user_id"`
	Limit    int    `json:"limit"` // rows to keep per statement; NoLimit for the cap
	RunID    string `json:"run_id"`
	Rollback bool   `json:"rollback"` // dry run: roll back at the end
	Elevate  bool   `json:"elevate"`  // allow a retry as supabase_admin after a permission error
}

// ExecResult is the answer of sql/exec.
type ExecResult struct {
	RunResult
	RolledBack bool `json:"rolled_back"`         // nothing was saved
	Atomic     bool `json:"atomic"`              // the script ran in one transaction
	Limit      int  `json:"limit"`               // rows kept per statement
	Committed  bool `json:"committed"`           // COMMIT succeeded
	Cancelled  bool `json:"cancelled,omitempty"` // reserved
}

func init() {
	regProject("POST /api/admin/projects/{ref}/sql/exec", (*api).execSQL)
}

func (x *api) execSQL(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b ExecBody
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	if strings.TrimSpace(b.SQL) == "" {
		admin.WriteError(w, http.StatusBadRequest, "sql is empty")
		return
	}
	if b.Role == "" {
		b.Role = "postgres"
	}
	if !validRole(b.Role) {
		admin.WriteError(w, http.StatusBadRequest, "role must be one of "+strings.Join(Roles, ", "))
		return
	}
	if b.UserID != "" && (b.Role != "authenticated" || !uuidRe.MatchString(b.UserID)) {
		if b.Role != "authenticated" {
			b.UserID = ""
		} else {
			admin.WriteError(w, http.StatusUnprocessableEntity, "user id must be a UUID")
			return
		}
	}
	limit := RowLimit(b.Limit)
	if pr := admin.PrincipalFrom(r.Context()); pr != nil && pr.ReadOnly {
		x.execReadOnly(w, r, p, b, limit) // never on a superuser connection
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	if b.RunID != "" {
		x.running.set(p.Ref, b.RunID, int32(conn.PgConn().PID()))
		defer x.running.del(p.Ref, b.RunID)
	}
	res := x.execPlan(r.Context(), conn, p, b, limit)
	x.saveHistory(r.Context(), p.Ref, b.SQL, res.OK, res.MS)
	admin.WriteJSON(w, http.StatusOK, res)
}

func validRole(role string) bool {
	for _, ro := range Roles {
		if ro == role {
			return true
		}
	}
	return false
}

// RowLimit turns the caller's limit into the number of rows to keep.
func RowLimit(n int) int {
	switch {
	case n < 0:
		return MaxExecRows
	case n == 0:
		return DefaultRowLimit
	case n > MaxExecRows:
		return MaxExecRows
	}
	return n
}

var (
	// Statements that cannot run in a transaction block, or that end one.
	nonAtomicRe = regexp.MustCompile(`(?i)^(?:begin|start\s+transaction|commit|end|rollback|abort|savepoint|release|prepare\s+transaction|vacuum|create\s+database|drop\s+database|create\s+tablespace|drop\s+tablespace|alter\s+system|cluster\s*$|discard\s+all|listen|unlisten)\b` +
		`|(?i)^(?:create\s+(?:unique\s+)?index|drop\s+index|reindex\b.*?)\s+(?:\w+\s+)*concurrently\b` +
		`|(?i)^alter\s+database\s+\S+\s+set\s+tablespace\b`)
	// A script that picks another role than the one the reader chose.
	roleSwitchRe = regexp.MustCompile(`(?i)\b(?:set|reset)\s+(?:local\s+|session\s+)?"?(?:role|session\s+authorization|session_authorization)"?(?:\s|;|$)|\breset\s+all\b`)
)

// stripped removes comments and string literals, so a keyword inside text
// does not count.
func stripped(s string) string {
	t := stripBlock.ReplaceAllString(s, " ")
	t = stripLine.ReplaceAllString(t, " ")
	t = stripStr.ReplaceAllString(t, "''")
	return strings.TrimSpace(t)
}

// NeedsAutocommit reports whether a statement cannot run inside the
// transaction that wraps a script.
func NeedsAutocommit(stmt string) bool { return nonAtomicRe.MatchString(stripped(stmt)) }

// SwitchesRole reports whether a statement changes the session role.
func SwitchesRole(stmt string) bool { return roleSwitchRe.MatchString(stripped(stmt)) }

func failResult(role string, limit int, sql, msg string) *ExecResult {
	return &ExecResult{
		RunResult: RunResult{Role: role, Statements: []StatementResult{{SQL: sql, Error: &PGError{Message: msg}}}},
		Limit:     limit,
	}
}

func (x *api) execPlan(ctx context.Context, conn *pgx.Conn, p *project.Project, b ExecBody, limit int) *ExecResult {
	cleaned, skipped := cron.SkipExtensionStatements(b.SQL)
	stmts := migrate.Split(cleaned)
	atomic := true
	for _, s := range stmts {
		if SwitchesRole(s) {
			return failResult(b.Role, limit, s, "This script changes the role (SET ROLE, RESET ROLE or SET SESSION AUTHORIZATION). "+
				"Run as "+b.Role+" would not mean what it says. Use the Run as selector instead, or remove that statement.")
		}
		if NeedsAutocommit(s) {
			atomic = false
		}
	}
	if !atomic {
		if b.Rollback {
			return failResult(b.Role, limit, "", "Roll back needs one transaction. This script holds a statement that cannot run inside a transaction "+
				"(COMMIT, VACUUM, CREATE INDEX CONCURRENTLY and similar). Turn Roll back off, or remove that statement.")
		}
		rb := x.exec(ctx, conn, p, runBody{SQL: b.SQL, Role: b.Role, UserID: b.UserID, Limit: limit, RunID: b.RunID, Elevate: b.Elevate})
		return &ExecResult{RunResult: *rb, Limit: limit, Committed: rb.OK}
	}
	return x.execAtomic(ctx, conn, p, b, limit, cleaned, stmts, skipped)
}

func (x *api) execAtomic(ctx context.Context, conn *pgx.Conn, p *project.Project, b ExecBody, limit int, cleaned string, stmts []string, skipped []cron.SkippedStatement) *ExecResult {
	start := time.Now()
	res := &ExecResult{RunResult: RunResult{Role: b.Role, Statements: []StatementResult{}}, Atomic: true, Limit: limit}
	for _, s := range skipped {
		res.Warnings = append(res.Warnings, fmt.Sprintf("Skipped: %s is provided by kilerstack (see Cron). Line %d.", s.Extension, s.Line))
	}
	finish := func() *ExecResult { res.MS = time.Since(start).Milliseconds(); return res }
	bad := func(err error) *ExecResult {
		res.Statements = append(res.Statements, StatementResult{SQL: "(setup)", Error: toPGError(err)})
		return finish()
	}
	if err := fixOwner(ctx, conn, p.DBName); err != nil {
		return bad(err)
	}
	for _, q := range []string{
		"set statement_timeout = '" + statementTO + "'",
		"set idle_in_transaction_session_timeout = '60s'",
		`set search_path = "$user", public, extensions`,
		"begin",
	} {
		if _, err := conn.Exec(ctx, q); err != nil {
			return bad(err)
		}
	}
	rollback := func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), "rollback")
		res.RolledBack = true
	}
	o := stmtOpts{role: b.Role, elevate: b.Elevate, budget: newRowBudget(), session: sessionUser(ctx, conn)}
	if err := Impersonate(ctx, conn, b.Role, b.UserID); err != nil {
		rollback()
		return bad(err)
	}
	res.OK = true
	ddl := false
	cursor := 0
	for _, s := range stmts {
		line := 1 + strings.Count(cleaned[:cursor], "\n")
		if i := strings.Index(cleaned[cursor:], s); i >= 0 {
			line = 1 + strings.Count(cleaned[:cursor+i], "\n")
			cursor += i + len(s)
		}
		so := o
		if re, ok := cron.RewriteAlterDatabase(s); ok {
			res.Warnings = append(res.Warnings, "ALTER DATABASE postgres ran on this project's database ("+p.DBName+"). Line "+strconv.Itoa(line)+".")
			s = re
			so.elevate = true // see runBody exec: the rewritten form is fixed
		}
		sr := runAtomicStmt(ctx, conn, s, limit, so)
		if sr.Error != nil {
			if sr.Error.Position > 0 {
				sr.Error.Line, sr.Error.Column = lineCol(s, sr.Error.Position, line)
			} else {
				sr.Error.Line = line
			}
			res.OK = false
		}
		if isDDLTag(sr.Tag) {
			ddl = true
		}
		res.Statements = append(res.Statements, sr)
		if sr.Error != nil {
			break
		}
	}
	switch {
	case !res.OK:
		rollback()
		if len(res.Statements) > 1 {
			res.Warnings = append(res.Warnings, "A statement failed, so the whole script was rolled back. No earlier statement changed data.")
		}
	case b.Rollback:
		rollback()
		res.Warnings = append(res.Warnings, "Rolled back as asked. Database changes were not saved. Effects outside the database are not undone: sequence values, operating system commands and other sessions.")
	default:
		if _, err := conn.Exec(ctx, "commit"); err != nil {
			res.OK = false
			res.Statements = append(res.Statements, StatementResult{SQL: "(commit)", Error: toPGError(err)})
			rollback()
		} else {
			res.Committed = true
		}
	}
	if ddl && res.Committed {
		if _, err := conn.Exec(ctx, "notify pgrst, 'reload schema'"); err == nil {
			res.SchemaReloaded = true
		}
	}
	return finish()
}

// runAtomicStmt runs one statement inside the script transaction. A savepoint
// lets it recover after the editor stopped a big read, and (role postgres)
// retry as supabase_admin after a permission error when the reader allowed it,
// like db push does.
func runAtomicStmt(ctx context.Context, conn *pgx.Conn, stmt string, limit int, o stmtOpts) StatementResult {
	canStop := isPlainRead(stmt) && !callsUserFunction(ctx, conn, stmt)
	if o.role != "postgres" && !canStop {
		sr := runStmt(ctx, conn, stmt, limit, o, false)
		return checkedRole(ctx, conn, stmt, sr, o)
	}
	if _, err := conn.Exec(ctx, "savepoint gb_stmt"); err != nil {
		return StatementResult{SQL: stmt, Error: toPGError(err)}
	}
	sr := runStmt(ctx, conn, stmt, limit, o, canStop)
	if sr.Error == nil {
		if sr.selfCancelled {
			if _, err := conn.Exec(ctx, "rollback to savepoint gb_stmt"); err != nil {
				return StatementResult{SQL: stmt, Error: toPGError(err)}
			}
		}
		_, _ = conn.Exec(ctx, "release savepoint gb_stmt")
		return checkedRole(ctx, conn, stmt, sr, o)
	}
	if sr.Error.Code == "42501" && o.role == "postgres" {
		if why := elevationRefusal(stmt); why != "" {
			sr.Error.Hint = why
			return sr
		}
		if !o.elevate {
			sr.NeedsElevate = true
			return sr
		}
		if _, err := conn.Exec(ctx, "rollback to savepoint gb_stmt"); err == nil {
			if _, err := conn.Exec(ctx, "set local role supabase_admin"); err == nil {
				again := runStmt(ctx, conn, stmt, limit, o, false)
				_, _ = conn.Exec(ctx, "set local role postgres")
				again.Elevated = true
				if again.Error == nil {
					_, _ = conn.Exec(ctx, "release savepoint gb_stmt")
				}
				// On failure show the real cause, not the first permission error.
				return again
			}
		}
	}
	return sr
}

// checkedRole turns a result into an error when the statement left the role of the run.
func checkedRole(ctx context.Context, conn *pgx.Conn, stmt string, sr StatementResult, o stmtOpts) StatementResult {
	if e := verifyRole(ctx, conn, o); e != nil {
		return StatementResult{SQL: stmt, MS: sr.MS, Error: e}
	}
	return sr
}
