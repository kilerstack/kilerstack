package dbadmin

import (
	"context"
	_ "embed"
	"net/http"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/migrate"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// SQL of a read-only admin token (admin/scope.go). A text check of the SQL is
// not enough: string literals, query_to_xml, set_config('session_authorization')
// or COPY ... TO PROGRAM get past it on a superuser connection. So this path
// never uses one. It logs in as supabase_read_only_user (no superuser, reads
// through pg_read_all_data) in a READ ONLY transaction that always rolls back.
// The role the caller picks is ignored: the token can only read.

//go:embed sql/0610_read_only_login.sql
var readOnlyLoginSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0610_read_only_login", Target: dbschema.Template, SQL: readOnlyLoginSQL})
}

// ReadOnlyRole is the database login of read-only tokens.
const ReadOnlyRole = "supabase_read_only_user"

const readOnlyTimeout = 30 * time.Second

func (x *api) execReadOnly(w http.ResponseWriter, r *http.Request, p *project.Project, b ExecBody, limit int) {
	ctx := r.Context()
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, err := pg.Connect(cctx, x.a.Manager.Cfg.LoopbackDSN(ReadOnlyRole, p.DBName))
	cancel()
	if err != nil {
		admin.WriteError(w, http.StatusServiceUnavailable, "project database is not reachable for read-only SQL: "+err.Error())
		return
	}
	defer conn.Close(context.WithoutCancel(ctx))

	start := time.Now()
	res := &ExecResult{RunResult: RunResult{Role: ReadOnlyRole, Statements: []StatementResult{}}, Atomic: true, RolledBack: true, Limit: limit}
	fail := func(stmt string, err error) {
		res.Statements = append(res.Statements, StatementResult{SQL: stmt, Error: toPGError(err)})
	}
	// "select 1" takes the first snapshot: after it, SET TRANSACTION READ WRITE is refused.
	if _, err := conn.Exec(ctx, "begin transaction read only; set local statement_timeout = '"+readOnlyTimeout.String()+"'; select 1"); err != nil {
		fail("(setup)", err)
	} else {
		res.OK = true
		o := stmtOpts{role: ReadOnlyRole, budget: newRowBudget(), extended: true}
		for _, s := range migrate.Split(b.SQL) {
			if NeedsAutocommit(s) {
				res.OK = false
				res.Statements = append(res.Statements, StatementResult{SQL: s, Error: &PGError{
					Message: "a read-only token cannot end or control the transaction (COMMIT, ROLLBACK, VACUUM and similar)"}})
				break
			}
			sr := runStmt(ctx, conn, s, limit, o, false)
			// The statement must leave us inside the same read-only transaction.
			if sr.Error == nil && conn.PgConn().TxStatus() != 'T' {
				sr.Error = &PGError{Message: "the statement left the read-only transaction; stopped"}
			}
			res.Statements = append(res.Statements, sr)
			if sr.Error != nil {
				res.OK = false
				break
			}
		}
	}
	_, _ = conn.Exec(context.WithoutCancel(ctx), "rollback")
	res.MS = time.Since(start).Milliseconds()
	admin.WriteJSON(w, http.StatusOK, res)
}
