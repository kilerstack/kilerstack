package plugin

// Declarative pages (docs/plugins.md, "UI"): the panel asks for a page and
// gets its blocks evaluated, as JSON. SQL of a block runs as the plugin login
// in a read-only transaction that always rolls back: one statement per
// block (extended protocol), 30 s, capped rows and bytes. Phase 2 reuses the
// same block JSON for the blocks a UI function returns.

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/migrate"
	"github.com/kilerstack/kilerstack/internal/project"
)

// UIVersion is the version of the block catalog the answer uses.
const UIVersion = 1

const (
	pageTimeout     = 30 * time.Second
	defaultPageSize = 20
	maxPageSize     = 500
	maxCellChars    = 2000
	maxPageBytes    = 512 << 10
)

// StatValue is one evaluated number of a stats block.
type StatValue struct {
	Label string `json:"label"`
	Value any    `json:"value"`
	Error string `json:"error,omitempty"`
}

// PageBlock is one evaluated block. Which fields are set depends on Type.
type PageBlock struct {
	Type  string      `json:"type"`
	Items []StatValue `json:"items,omitempty"` // stats
	// table
	Source    string   `json:"source,omitempty"`
	Columns   []string `json:"columns,omitempty"`
	Rows      [][]any  `json:"rows,omitempty"`
	Page      int      `json:"page,omitempty"`
	PageSize  int      `json:"page_size,omitempty"`
	HasMore   bool     `json:"has_more,omitempty"`
	Sort      string   `json:"sort,omitempty"`
	Desc      bool     `json:"desc,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
	// markdown, alert
	Text  string `json:"text,omitempty"`
	Level string `json:"level,omitempty"`
	Error string `json:"error,omitempty"`
}

// PageAnswer is the answer of the pages route.
type PageAnswer struct {
	UI     int         `json:"ui"`
	Plugin string      `json:"plugin"`
	Page   string      `json:"page"`
	Title  string      `json:"title"`
	Blocks []PageBlock `json:"blocks"`
}

// TableState is the paging and sort the panel asks for one table block.
type TableState struct {
	Page int    `json:"page"`
	Sort string `json:"sort"`
	Desc bool   `json:"desc"`
}

// pageReadable are the first words a block statement may start with.
var pageReadable = map[string]bool{"select": true, "with": true, "values": true, "table": true}

// EvalPage evaluates the blocks of a declarative page. state maps the index
// of a table block to its paging and sort.
func (s *Service) EvalPage(ctx context.Context, p *project.Project, id, pageID string, state map[int]TableState) (*PageAnswer, error) {
	rec, err := s.installed(ctx, p.Ref, id)
	if err != nil {
		return nil, err
	}
	var page *Page
	if rec.Manifest.UI != nil {
		for i := range rec.Manifest.UI.Pages {
			if rec.Manifest.UI.Pages[i].ID == pageID {
				page = &rec.Manifest.UI.Pages[i]
			}
		}
	}
	if page == nil {
		return nil, refuse(404, "plugin %s has no page %s", id, pageID)
	}
	if page.Function != "" {
		return nil, refuse(400, "page %s is drawn by function %s: server-driven pages are not supported yet", pageID, page.Function)
	}
	out := &PageAnswer{UI: UIVersion, Plugin: id, Page: page.ID, Title: page.Title, Blocks: []PageBlock{}}
	needSQL := false
	for _, b := range page.Blocks {
		needSQL = needSQL || b.Type == "stats" || b.Type == "table"
	}
	var conn *pgx.Conn
	if needSQL {
		if err := s.ensureLoginFresh(ctx, p, id); err != nil {
			return nil, err
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		conn, err = connectAs(cctx, s.m.Cfg, p, id, pageTimeout)
		cancel()
		if err != nil {
			return nil, refuse(503, "connect as the plugin login: %v", err)
		}
		defer conn.Close(context.WithoutCancel(ctx))
		ctx, cancel = context.WithTimeout(ctx, pageTimeout+5*time.Second)
		defer cancel()
		// "select 1" takes the snapshot: after it, SET TRANSACTION READ WRITE is refused.
		if _, err := conn.Exec(ctx, "begin transaction read only; set local statement_timeout = '30s'; select 1"); err != nil {
			return nil, fmt.Errorf("read-only transaction: %w", err)
		}
		defer conn.Exec(context.WithoutCancel(ctx), "rollback")
	}
	budget := maxPageBytes
	for i, b := range page.Blocks {
		pb := PageBlock{Type: b.Type}
		switch b.Type {
		case "stats":
			for _, it := range b.Items {
				sv := StatValue{Label: it.Label}
				sv.Value, err = statValue(ctx, conn, it.SQL)
				if err != nil {
					sv.Error = sqlMessage(err)
				}
				pb.Items = append(pb.Items, sv)
			}
		case "table":
			evalTable(ctx, conn, b, state[i], &pb, &budget)
		case "markdown":
			pb.Text = b.Text
		case "alert":
			pb.Text, pb.Level = b.Text, b.Level
			if pb.Level == "" {
				pb.Level = "info"
			}
		}
		out.Blocks = append(out.Blocks, pb)
	}
	return out, nil
}

// inBlock runs f inside a savepoint, so a failed block does not end the
// read-only transaction, and checks that f left the transaction as it was.
func inBlock(ctx context.Context, conn *pgx.Conn, f func() error) error {
	if _, err := conn.Exec(ctx, "savepoint block"); err != nil {
		return err
	}
	err := f()
	if err == nil && conn.PgConn().TxStatus() != 'T' {
		err = errors.New("the statement left the read-only transaction")
	}
	if err != nil {
		if conn.PgConn().TxStatus() == 'E' || conn.PgConn().TxStatus() == 'T' {
			_, _ = conn.Exec(ctx, "rollback to savepoint block")
		}
		return err
	}
	_, err = conn.Exec(ctx, "release savepoint block")
	return err
}

// checkStatement allows one read statement.
func checkStatement(sql string) (string, error) {
	stmts := migrate.Split(sql)
	if len(stmts) != 1 {
		return "", errors.New("a block runs exactly one statement")
	}
	if w := firstWord(stmts[0]); !pageReadable[w] {
		return "", fmt.Errorf("a block reads data only: %s is not allowed (use select, with, values or table)", strings.ToUpper(w))
	}
	return stmts[0], nil
}

// statValue runs a stats statement: the first column of the first row.
func statValue(ctx context.Context, conn *pgx.Conn, sql string) (any, error) {
	stmt, err := checkStatement(sql)
	if err != nil {
		return nil, err
	}
	var val any
	err = inBlock(ctx, conn, func() error {
		rows, err := conn.Query(ctx, stmt, pgx.QueryExecModeDescribeExec)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			vals, err := rows.Values()
			if err != nil {
				return err
			}
			if len(vals) > 0 {
				val, _ = cellValue(vals[0])
			}
		}
		rows.Close()
		return rows.Err()
	})
	return val, err
}

// evalTable reads one page of a table block.
func evalTable(ctx context.Context, conn *pgx.Conn, b Block, st TableState, pb *PageBlock, budget *int) {
	pb.Source, pb.Columns = b.Source, b.Columns
	pb.PageSize = b.PageSize
	if pb.PageSize <= 0 {
		pb.PageSize = defaultPageSize
	}
	if pb.PageSize > maxPageSize {
		pb.PageSize = maxPageSize
	}
	pb.Page = max(st.Page, 1)
	schema, table, _ := strings.Cut(b.Source, ".")
	if !identRe.MatchString(schema) || !identRe.MatchString(table) {
		pb.Error = "bad source " + b.Source
		return
	}
	cols := "*"
	if len(b.Columns) > 0 {
		q := make([]string, len(b.Columns))
		for i, c := range b.Columns {
			q[i] = quoteIdent(c)
		}
		cols = strings.Join(q, ", ")
	}
	sql := "select " + cols + " from " + quoteIdent(schema) + "." + quoteIdent(table)
	if st.Sort != "" {
		known := len(b.Columns) == 0 && identRe.MatchString(st.Sort)
		for _, c := range b.Columns {
			known = known || c == st.Sort
		}
		if known {
			pb.Sort, pb.Desc = st.Sort, st.Desc
			sql += " order by " + quoteIdent(st.Sort)
			if st.Desc {
				sql += " desc"
			}
		}
	}
	sql += fmt.Sprintf(" limit %d offset %d", pb.PageSize+1, (pb.Page-1)*pb.PageSize)
	err := inBlock(ctx, conn, func() error {
		rows, err := conn.Query(ctx, sql, pgx.QueryExecModeDescribeExec)
		if err != nil {
			return err
		}
		defer rows.Close()
		if len(pb.Columns) == 0 {
			for _, f := range rows.FieldDescriptions() {
				pb.Columns = append(pb.Columns, f.Name)
			}
		}
		pb.Rows = [][]any{}
		for rows.Next() {
			if len(pb.Rows) == pb.PageSize {
				pb.HasMore = true
				break
			}
			vals, err := rows.Values()
			if err != nil {
				return err
			}
			row := make([]any, len(vals))
			size := 0
			for i, v := range vals {
				var n int
				row[i], n = cellValue(v)
				size += n
			}
			if *budget -= size; *budget < 0 {
				pb.Truncated, pb.HasMore = true, true
				break
			}
			pb.Rows = append(pb.Rows, row)
		}
		rows.Close()
		return rows.Err()
	})
	if err != nil {
		pb.Error, pb.Rows = sqlMessage(err), nil
	}
}

// cellValue turns a database value into JSON: numbers, booleans and null
// stay; everything else becomes text, cut at maxCellChars. It also returns
// about how many bytes the value takes.
func cellValue(v any) (any, int) {
	switch x := v.(type) {
	case nil:
		return nil, 4
	case bool:
		return x, 5
	case int8, int16, int32, int64, int, uint8, uint16, uint32, uint64:
		return x, 20
	case float32:
		return floatValue(float64(x))
	case float64:
		return floatValue(x)
	case string:
		return cutText(x)
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano), 32
	case []byte:
		return cutText(`\x` + hex.EncodeToString(x))
	case [16]byte: // uuid
		h := hex.EncodeToString(x[:])
		return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], 36
	}
	b, err := json.Marshal(v)
	if err != nil {
		return cutText(fmt.Sprint(v))
	}
	if len(b) > 0 && b[0] == '"' {
		var s string
		if json.Unmarshal(b, &s) == nil {
			return cutText(s)
		}
	}
	if json.Valid(b) && (b[0] == '-' || b[0] >= '0' && b[0] <= '9') {
		return json.Number(b), len(b) // numeric
	}
	return cutText(string(b))
}

func floatValue(f float64) (any, int) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return fmt.Sprint(f), 8
	}
	return f, 24
}

func cutText(s string) (any, int) {
	if utf8.RuneCountInString(s) > maxCellChars {
		r := []rune(s)
		s = string(r[:maxCellChars]) + "…"
	}
	return s, len(s) + 2
}

// sqlMessage is the message of a database error without the driver prefix.
func sqlMessage(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Message
	}
	return err.Error()
}

// POST /api/admin/projects/{ref}/plugins/{id}/pages/{page}
// body (optional): {"tables": {"1": {"page": 2, "sort": "created_at", "desc": true}}}
// A read: a read-only token may call it (admin/scope.go).
func (s *Service) apiPage(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	var body struct {
		Tables map[int]TableState `json:"tables"`
	}
	if r.ContentLength != 0 && !admin.ReadJSON(w, r, &body) {
		return
	}
	ans, err := s.EvalPage(r.Context(), p, id, r.PathValue("page"), body.Tables)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, ans)
}
