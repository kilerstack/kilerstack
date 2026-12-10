package dbadmin

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/cron"
	"github.com/kilerstack/kilerstack/internal/migrate"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Limits of one editor run.
const (
	DefaultRowLimit = 1000
	MaxRowLimit     = 5000
	maxCellChars    = 10000
	statementTO     = "30s"
	historyKeep     = 50
	maxHistorySQL   = 50000
)

// Roles the editor can run as.
var Roles = []string{"postgres", "service_role", "authenticated", "anon"}

type runningSet struct {
	mu sync.Mutex
	m  map[string]int32 // run id -> backend pid
}

// The key holds the project ref too: a run id of project A never cancels a run of project B.
func runKey(ref, id string) string { return ref + "\x00" + id }

func (s *runningSet) set(ref, id string, pid int32) {
	if id == "" {
		return
	}
	s.mu.Lock()
	s.m[runKey(ref, id)] = pid
	s.mu.Unlock()
}
func (s *runningSet) del(ref, id string) { s.mu.Lock(); delete(s.m, runKey(ref, id)); s.mu.Unlock() }
func (s *runningSet) get(ref, id string) (int32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pid, ok := s.m[runKey(ref, id)]
	return pid, ok
}

// Column is one result column.
type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// StatementResult is the outcome of one statement.
type StatementResult struct {
	SQL       string      `json:"sql"`
	Tag       string      `json:"tag"` // command tag, such as "UPDATE 3" or "SELECT 10"
	HasRows   bool        `json:"has_rows"`
	Columns   []Column    `json:"columns,omitempty"`
	Rows      [][]*string `json:"rows,omitempty"`
	Total     int         `json:"total"`     // rows the statement returned
	Truncated bool        `json:"truncated"` // Total is larger than len(Rows)
	// TotalIsLowerBound: the editor stopped the read when the row limit was full, so Total is "at least".
	TotalIsLowerBound bool     `json:"total_is_lower_bound,omitempty"`
	ByteCapped        bool     `json:"byte_capped,omitempty"`   // rows were cut because the result got too big
	NeedsElevate      bool     `json:"needs_elevate,omitempty"` // permission denied: the reader may run it as supabase_admin
	selfCancelled     bool     // the editor stopped the read itself
	MS                int64    `json:"ms"`
	Elevated          bool     `json:"elevated,omitempty"` // ran as supabase_admin after a permission error
	Error             *PGError `json:"error,omitempty"`
}

// RunResult is the reply of POST sql/run.
type RunResult struct {
	OK             bool              `json:"ok"`
	MS             int64             `json:"ms"`
	Role           string            `json:"role"`
	Warnings       []string          `json:"warnings,omitempty"`
	Statements     []StatementResult `json:"statements"`
	SchemaReloaded bool              `json:"schema_reloaded"`
}

type runBody struct {
	SQL     string `json:"sql"`
	Role    string `json:"role"`
	UserID  string `json:"user_id"`
	Limit   int    `json:"limit"`
	RunID   string `json:"run_id"`
	Elevate bool   `json:"elevate"` // allow a retry as supabase_admin after a permission error
}

func (x *api) runSQL(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b runBody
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
	ok := false
	for _, ro := range Roles {
		ok = ok || ro == b.Role
	}
	if !ok {
		admin.WriteError(w, http.StatusBadRequest, "role must be one of "+strings.Join(Roles, ", "))
		return
	}
	if b.Role == "authenticated" && b.UserID != "" {
		if !uuidRe.MatchString(b.UserID) {
			admin.WriteError(w, http.StatusUnprocessableEntity, "user id must be a UUID")
			return
		}
	}
	if b.Limit <= 0 || b.Limit > MaxRowLimit {
		b.Limit = DefaultRowLimit
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	if pid := conn.PgConn().PID(); b.RunID != "" {
		x.running.set(p.Ref, b.RunID, int32(pid))
		defer x.running.del(p.Ref, b.RunID)
	}
	res := x.exec(r.Context(), conn, p, b)
	x.saveHistory(r.Context(), p.Ref, b.SQL, res.OK, res.MS)
	admin.WriteJSON(w, http.StatusOK, res)
}

func (x *api) exec(ctx context.Context, conn *pgx.Conn, p *project.Project, b runBody) *RunResult {
	start := time.Now()
	res := &RunResult{Role: b.Role, Statements: []StatementResult{}}
	cleaned, skipped := cron.SkipExtensionStatements(b.SQL)
	for _, s := range skipped {
		res.Warnings = append(res.Warnings, fmt.Sprintf("Skipped: %s is provided by kilerstack (see Cron). Line %d.", s.Extension, s.Line))
	}
	stmts := migrate.Split(cleaned)
	if err := fixOwner(ctx, conn, p.DBName); err != nil {
		res.Statements = append(res.Statements, StatementResult{SQL: "(setup)", Error: toPGError(err)})
		res.MS = time.Since(start).Milliseconds()
		return res
	}
	o := stmtOpts{role: b.Role, elevate: b.Elevate, budget: newRowBudget(), session: sessionUser(ctx, conn)}
	if err := setupSession(ctx, conn, b); err != nil {
		res.Statements = append(res.Statements, StatementResult{SQL: "(setup)", Error: toPGError(err)})
		res.MS = time.Since(start).Milliseconds()
		return res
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
			// kilerstack wrote this statement itself (ALTER DATABASE <this project> SET ...): setting a custom
			// parameter needs more than postgres has, and the form is fixed, so it may use supabase_admin.
			so.elevate = true
		}
		sr := runOne(ctx, conn, s, b.Limit, so)
		if sr.Error != nil {
			if sr.Error.Position > 0 {
				sr.Error.Line, sr.Error.Column = lineCol(s, sr.Error.Position, line)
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
	if ddl && conn.PgConn().TxStatus() == 'I' {
		if _, err := conn.Exec(ctx, "notify pgrst, 'reload schema'"); err == nil {
			res.SchemaReloaded = true
		}
	}
	res.MS = time.Since(start).Milliseconds()
	return res
}

// fixOwner gives the project DB to role postgres. A project is cloned by
// supabase_admin from the template, and postgres could not create objects in
// schema public otherwise (db push does the same).
func fixOwner(ctx context.Context, conn *pgx.Conn, db string) error {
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

func setupSession(ctx context.Context, conn *pgx.Conn, b runBody) error {
	for _, q := range []string{
		"set statement_timeout = '" + statementTO + "'",
		"set idle_in_transaction_session_timeout = '60s'",
	} {
		if _, err := conn.Exec(ctx, q); err != nil {
			return err
		}
	}
	// Same claims as the script transaction (Impersonate), but for the whole session.
	return impersonate(ctx, conn, b.Role, b.UserID, false)
}

// runOne runs one statement with the simple protocol, so every value comes
// back as text. The statement runs in autocommit mode (no script transaction).
func runOne(ctx context.Context, conn *pgx.Conn, stmt string, limit int, o stmtOpts) StatementResult {
	canStop := conn.PgConn().TxStatus() == 'I' && isPlainRead(stmt) && !callsUserFunction(ctx, conn, stmt)
	sr := runStmt(ctx, conn, stmt, limit, o, canStop)
	if sr.Error == nil {
		if e := verifyRole(ctx, conn, o); e != nil {
			return StatementResult{SQL: stmt, MS: sr.MS, Error: e}
		}
	}
	if sr.Error != nil && sr.Error.Code == "42501" && o.role == "postgres" && conn.PgConn().TxStatus() == 'I' {
		// Role postgres lacks the privilege (for example a policy on
		// storage.objects). Run it as supabase_admin only when the reader said so.
		if why := elevationRefusal(stmt); why != "" {
			sr.Error.Hint = why
			return sr
		}
		if !o.elevate {
			sr.NeedsElevate = true
			return sr
		}
		if _, err := conn.Exec(ctx, "set role supabase_admin"); err == nil {
			again := runStmt(ctx, conn, stmt, limit, o, false)
			_, _ = conn.Exec(ctx, "set role postgres")
			again.Elevated = true
			return again // on failure: the real cause, not the first permission error
		}
	}
	return sr
}

// runStmt reads the rows of one statement. It keeps at most limit rows and
// the byte budget. A plain read (canStop) is stopped at the server as soon as
// the limit is full, so "limit 100" on a huge join returns at once.
func runStmt(ctx context.Context, conn *pgx.Conn, stmt string, limit int, o stmtOpts, canStop bool) StatementResult {
	sr := StatementResult{SQL: stmt}
	t0 := time.Now()
	args := []any{pgx.QueryExecModeSimpleProtocol}
	if o.extended {
		// text results, like the simple protocol, so the cells read the same
		args = []any{pgx.QueryExecModeExec, pgx.QueryResultFormats{pgx.TextFormatCode}}
	}
	rows, err := conn.Query(ctx, stmt, args...)
	if err != nil {
		sr.Error = toPGError(err)
		sr.MS = time.Since(t0).Milliseconds()
		return sr
	}
	fds := rows.FieldDescriptions()
	if len(fds) > 0 {
		sr.HasRows = true
		sr.Rows = [][]*string{}
		for _, fd := range fds {
			typ := fmt.Sprintf("oid:%d", fd.DataTypeOID)
			if t, ok := conn.TypeMap().TypeForOID(fd.DataTypeOID); ok {
				typ = t.Name
			}
			sr.Columns = append(sr.Columns, Column{Name: fd.Name, Type: typ})
		}
	}
	budget := o.budget
	if budget == nil {
		budget = newRowBudget()
	}
	stmtLeft := StatementBytes
	stopped := false
	for rows.Next() {
		sr.Total++
		if sr.Truncated {
			continue // only count (or drain what the server already sent)
		}
		raw := rows.RawValues()
		size := rowBytes(raw)
		if len(sr.Rows) >= limit || size > stmtLeft || size > budget.left {
			sr.Truncated = true
			sr.ByteCapped = len(sr.Rows) < limit
			if canStop && !stopped {
				stopped = true
				stopRead(conn)
			}
			continue
		}
		stmtLeft -= size
		budget.left -= size
		row := make([]*string, len(raw))
		for i, v := range raw {
			if v != nil {
				s := string(v)
				if len(s) > maxCellChars {
					s = cutUTF8(s, maxCellChars)
				}
				row[i] = &s
			}
		}
		sr.Rows = append(sr.Rows, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		if stopped && isQueryCanceled(err) {
			// We stopped it ourselves. The rows are the first ones; the count is a lower bound.
			sr.selfCancelled, sr.TotalIsLowerBound = true, true
			sr.Tag = "SELECT"
		} else {
			sr.Error = toPGError(err)
		}
	}
	if sr.Tag == "" {
		sr.Tag = rows.CommandTag().String()
	}
	sr.MS = time.Since(t0).Milliseconds()
	return sr
}

var ddlTagRe = regexp.MustCompile(`^(CREATE|ALTER|DROP|COMMENT|GRANT|REVOKE)\b`)

func isDDLTag(tag string) bool { return ddlTagRe.MatchString(tag) }

// lineCol turns a 1-based character position inside stmt into a line and
// column of the whole script. firstLine is the line where stmt starts.
func lineCol(stmt string, pos, firstLine int) (int, int) {
	rs := []rune(stmt)
	if pos < 1 {
		pos = 1
	}
	if pos > len(rs)+1 {
		pos = len(rs) + 1
	}
	line, col := firstLine, 1
	for _, c := range rs[:pos-1] {
		if c == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return line, col
}

func (x *api) cancelSQL(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		RunID string `json:"run_id"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	pid, ok := x.running.get(p.Ref, b.RunID)
	if !ok {
		admin.WriteJSON(w, http.StatusOK, map[string]any{"cancelled": false})
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	var done bool
	_ = conn.QueryRow(r.Context(), `select pg_cancel_backend($1)`, pid).Scan(&done)
	admin.WriteJSON(w, http.StatusOK, map[string]any{"cancelled": done})
}

// ---- history ----

func (x *api) saveHistory(ctx context.Context, ref, sql string, ok bool, ms int64) {
	sql = cutUTF8(sql, maxHistorySQL)
	ctx = context.WithoutCancel(ctx)
	m := x.a.Manager.Meta
	if _, err := m.Exec(ctx, `insert into sql_history(ref, sql, ok, ms) values($1,$2,$3,$4)`, ref, sql, ok, int(ms)); err != nil {
		x.a.Log.Warn("sql history", "err", err)
		return
	}
	_, _ = m.Exec(ctx, `delete from sql_history where ref=$1 and id not in
		(select id from sql_history where ref=$1 order by id desc limit $2)`, ref, historyKeep)
}

func (x *api) history(w http.ResponseWriter, r *http.Request, p *project.Project) {
	rows, err := x.a.Manager.Meta.Query(r.Context(),
		`select id, sql, ran_at, ok, ms from sql_history where ref=$1 order by id desc limit $2`, p.Ref, historyKeep)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	type item struct {
		ID    int64     `json:"id"`
		SQL   string    `json:"sql"`
		RanAt time.Time `json:"ran_at"`
		OK    bool      `json:"ok"`
		MS    int       `json:"ms"`
	}
	out := []item{}
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.ID, &it.SQL, &it.RanAt, &it.OK, &it.MS); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, it)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"history": out})
}

// ---- dangerous statements ----

var (
	stripStr   = regexp.MustCompile(`(?s)'(?:[^']|'')*'`)
	stripLine  = regexp.MustCompile(`--[^\n]*`)
	stripBlock = regexp.MustCompile(`(?s)/\*.*?\*/`)
	dropRe     = regexp.MustCompile(`(?i)^drop\s+(?:owned|publication|subscription|table|schema|database|extension|view|materialized\s+view|function|type|index|policy|role|trigger|sequence|domain|user|group|rule|aggregate|procedure|routine|cast|collation|conversion|server|foreign\s+table|event\s+trigger)\b`)
	altDropRe  = regexp.MustCompile(`(?i)^alter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?([\w."]+).*?\bdrop\s+(column|constraint)\b`)
	truncRe    = regexp.MustCompile(`(?i)^truncate\b`)
	delRe      = regexp.MustCompile(`(?i)^delete\s+from\s+(?:only\s+)?([\w."]+)`)
	updRe      = regexp.MustCompile(`(?i)^update\s+(?:only\s+)?([\w."]+)`)
	whereRe    = regexp.MustCompile(`(?i)\bwhere\b`)
	// WHERE true, WHERE 1=1: the filter keeps every row.
	whereAllRe = regexp.MustCompile(`(?i)\bwhere\s+\(?\s*(?:true|1\s*=\s*1|'1'\s*=\s*'1')\s*\)?\s*(?:returning\b.*)?$`)
	doRe       = regexp.MustCompile(`(?i)^do\b`)
	cteWriteRe = regexp.MustCompile(`(?is)^with\b.*\b(?:delete\s+from|update\s+[\w."]+\s+set)\b`)
)

// DangerItem is one statement that needs a confirmation.
type DangerItem struct {
	Title string // short action for the dialog title, e.g. "DROP COLUMN on public.todos"
	Msg   string
}

// Dangerous lists the statements of a script that deserve a confirmation.
// It is a text check, not a parser, so it can miss odd forms; it never blocks
// a run by itself.
func Dangerous(sql string) []string {
	var out []string
	for _, d := range DangerItems(sql) {
		out = append(out, d.Msg)
	}
	return out
}

// DangerItems is Dangerous with a short title for each statement. It flags
// DROP, ALTER TABLE ... DROP COLUMN|CONSTRAINT, TRUNCATE, DELETE and UPDATE
// without a filter (or with WHERE true), DO blocks and data-changing CTEs.
func DangerItems(sql string) []DangerItem {
	var out []DangerItem
	for _, s := range migrate.Split(sql) {
		t := stripBlock.ReplaceAllString(s, " ")
		t = stripLine.ReplaceAllString(t, " ")
		t = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(stripStr.ReplaceAllString(t, "''")), ";"))
		switch {
		case dropRe.MatchString(t):
			out = append(out, DangerItem{"DROP", "This statement drops an object: " + oneLine(t)})
		case altDropRe.MatchString(t):
			m := altDropRe.FindStringSubmatch(t)
			out = append(out, DangerItem{"DROP " + strings.ToUpper(m[2]) + " on " + m[1], "This statement drops a " + strings.ToLower(m[2]) + " of " + m[1] + ": " + oneLine(t)})
		case truncRe.MatchString(t):
			out = append(out, DangerItem{"TRUNCATE", "This statement empties a table: " + oneLine(t)})
		case delRe.MatchString(t) && (!whereRe.MatchString(t) || whereAllRe.MatchString(t)):
			n := delRe.FindStringSubmatch(t)[1]
			out = append(out, DangerItem{"DELETE on " + n, "This statement deletes every row of " + n + " (no filter)."})
		case updRe.MatchString(t) && (!whereRe.MatchString(t) || whereAllRe.MatchString(t)):
			n := updRe.FindStringSubmatch(t)[1]
			out = append(out, DangerItem{"UPDATE on " + n, "This statement updates every row of " + n + " (no filter)."})
		case doRe.MatchString(t):
			out = append(out, DangerItem{"a DO block", "A DO block runs code that can change data. Review before running."})
		case cteWriteRe.MatchString(t):
			out = append(out, DangerItem{"a data-changing query", "This query changes data inside a WITH clause. Review before running."})
		}
	}
	return out
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 80 {
		s = s[:80] + "..."
	}
	return s
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
