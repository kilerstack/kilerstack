package dbadmin

// Guards of the SQL editor: memory budget, early stop of a big read, a check
// that a script keeps the role the reader picked, and the rules for running a
// statement as supabase_admin.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Memory budget of one run. A statement keeps at most StatementBytes of cell
// text, a whole script at most RunBytes. A result that hits the budget is cut
// and marked "byte_capped".
const (
	StatementBytes = 32 << 20
	RunBytes       = 64 << 20
)

// rowBudget is shared by the statements of one run.
type rowBudget struct{ left int }

func newRowBudget() *rowBudget { return &rowBudget{left: RunBytes} }

// stmtOpts carries the settings of one statement run.
type stmtOpts struct {
	role    string     // role the reader picked
	session string     // session_user of the connection, before SET ROLE
	elevate bool       // the reader allowed supabase_admin after a permission error
	budget  *rowBudget // shared byte budget of the run
	// extended runs each statement with the extended protocol: one statement per
	// call, so "commit; ..." in one string cannot leave the transaction (read-only tokens).
	extended bool
}

var (
	plainReadRe = regexp.MustCompile(`(?i)^(?:select|table|values|with)\b`)
	// text that makes a read unsafe to stop early: it writes, locks or has side effects
	readWriteRe = regexp.MustCompile(`(?i)\b(?:insert|update|delete|merge|into|nextval|setval|set_config|pg_terminate_backend|pg_cancel_backend|pg_notify|dblink\w*|lo_import|lo_export|lo_unlink)\b|\bfor\s+(?:update|share|no\s+key|key\s+share)\b`)
)

// isPlainRead says whether a statement only reads rows, so the editor may stop
// it as soon as the row limit is full. It is a text check and errs to "no".
func isPlainRead(stmt string) bool {
	t := stripped(stmt)
	return plainReadRe.MatchString(t) && !readWriteRe.MatchString(t)
}

var funcCallRe = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_$]*)\s*\(`)

// callsUserFunction reports whether a read calls a volatile function outside
// pg_catalog. Such a function may write; stopping the read early would undo
// its writes while the editor shows success. On any doubt it says yes.
func callsUserFunction(ctx context.Context, q execQuerier, stmt string) bool {
	seen := map[string]bool{}
	var names []string
	for _, m := range funcCallRe.FindAllStringSubmatch(stripped(stmt), -1) {
		n := strings.ToLower(m[1])
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return false
	}
	var found bool
	err := q.QueryRow(ctx, `select exists(select 1 from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where p.proname = any($1) and p.provolatile = 'v' and n.nspname not in ('pg_catalog', 'information_schema'))`, names).Scan(&found)
	return err != nil || found
}

// stmtBytes is the memory a row takes in the result.
func rowBytes(raw [][]byte) int {
	n := 24 * len(raw)
	for _, v := range raw {
		n += len(v)
	}
	return n
}

// ResultBytes sums the cell text of a statement result (for caches).
func (s StatementResult) ResultBytes() int {
	n := 0
	for _, r := range s.Rows {
		n += 24 * len(r)
		for _, v := range r {
			if v != nil {
				n += len(*v)
			}
		}
	}
	return n
}

// elevationRefusal returns a reason when a statement must never run as
// supabase_admin, even when the reader allowed it: it reaches the operating
// system, the server files, other sessions or the server config.
var elevationDenyRe = regexp.MustCompile(`(?i)\bcopy\b[^;]*\b(?:program)\b|\bpg_(?:read_file|read_binary_file|ls_dir|ls_\w+dir|stat_file|terminate_backend|cancel_backend|reload_conf|rotate_logfile|logfile_rotate|promote|switch_wal|drop_replication_slot|create_\w*replication_slot)\b|\balter\s+system\b|\bdblink\w*\b|\blo_(?:import|export)\b|\bcreate\s+(?:extension|language|server|foreign\s+data\s+wrapper|subscription)\b|\bcopy\b[^;]*\b(?:from|to)\s+'/`)

func elevationRefusal(stmt string) string {
	t := stripped(stmt)
	// stripped() blanks string literals; the path of COPY ... FROM '/x' needs the raw text.
	if elevationDenyRe.MatchString(t) || elevationDenyRe.MatchString(stripLine.ReplaceAllString(stripBlock.ReplaceAllString(stmt, " "), " ")) {
		return "supabase_admin is not available for statements that reach the operating system, server files, other sessions or the server config."
	}
	return ""
}

// verifyRole checks that the session still runs as the role the reader picked.
// A script can leave it: set_config('role', ...), SET "role", a DO block, SET SESSION AUTHORIZATION.
// Run as postgres is checked too: the connection's session user is
// supabase_admin, so "reset role" would otherwise run the rest as superuser.
// This is a guard for mistakes, not a wall: the panel admin owns the server.
func verifyRole(ctx context.Context, conn *pgx.Conn, o stmtOpts) *PGError {
	if o.role == "" {
		return nil
	}
	var cur, sess string
	if err := conn.QueryRow(ctx, `select current_user::text, session_user::text`).Scan(&cur, &sess); err != nil {
		return toPGError(err)
	}
	if cur != o.role || (o.session != "" && sess != o.session) {
		return &PGError{Message: fmt.Sprintf("This statement changed the role (it now runs as %s). Run as %s must hold for the whole script, so the script stopped. "+
			"Switch Run as to postgres, or remove the statement that changes the role.", cur, o.role)}
	}
	return nil
}

// sessionUser reads session_user before the role is set.
func sessionUser(ctx context.Context, q execQuerier) string {
	var s string
	if err := q.QueryRow(ctx, `select session_user::text`).Scan(&s); err != nil {
		return ""
	}
	return s
}

// stopRead asks the server to stop the statement that is streaming rows.
func stopRead(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = conn.PgConn().CancelRequest(ctx)
}

func isQueryCanceled(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "57014"
}

// cutUTF8 cuts s to at most n bytes without splitting a UTF-8 character.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
