package dbadmin

// Table Editor admin API, part 2: the data grid.
//
//	GET /api/admin/projects/{ref}/db/grid
//	    ?schema=&table=&page=&size=&sort=col:dir,col:dir&f=col.op.value (repeat)&role=&user=&exact=1
//
// Reads run in one read-only transaction. A role other than postgres is
// impersonated with SET LOCAL ROLE and request.jwt.claims, so row level
// security decides what the grid shows. The transaction always ends with
// ROLLBACK.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Row page sizes the grid accepts.
var GridSizes = []int{25, 50, 100, 500}

// GridSortMax is the number of sort keys a view can have.
const GridSortMax = 3

// SortSpec is one ORDER BY key.
type SortSpec struct {
	Col string `json:"col"`
	Dir string `json:"dir"`
}

// FilterSpec is one condition. Col "*" with Op "search" looks at every column.
type FilterSpec struct {
	Col string `json:"col"`
	Op  string `json:"op"`
	Val string `json:"val"`
}

// FilterOps lists the operators the grid knows, with their SQL.
var FilterOps = map[string]string{
	"eq": "=", "neq": "<>", "gt": ">", "gte": ">=", "lt": "<", "lte": "<=",
	"like": "like", "ilike": "ilike", "is": "is", "in": "in", "search": "search",
}

// ParseSort reads "a:asc,b:desc". Unknown columns are dropped by the caller.
func ParseSort(s string) []SortSpec {
	var out []SortSpec
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		col, dir := part, "asc"
		if i := strings.LastIndex(part, ":"); i > 0 {
			col, dir = part[:i], strings.ToLower(part[i+1:])
		}
		if dir != "desc" {
			dir = "asc"
		}
		out = append(out, SortSpec{Col: col, Dir: dir})
		if len(out) == GridSortMax {
			break
		}
	}
	return out
}

// FormatSort is the inverse of ParseSort.
func FormatSort(s []SortSpec) string {
	parts := make([]string, 0, len(s))
	for _, x := range s {
		parts = append(parts, x.Col+":"+x.Dir)
	}
	return strings.Join(parts, ",")
}

// ParseFilter reads "col.op.value". The column is matched against cols, so a
// column name that holds a dot still works.
func ParseFilter(s string, cols []string) (FilterSpec, bool) {
	if strings.HasPrefix(s, "*.search.") {
		return FilterSpec{Col: "*", Op: "search", Val: s[len("*.search."):]}, true
	}
	best := ""
	for _, c := range cols {
		if strings.HasPrefix(s, c+".") && len(c) > len(best) {
			best = c
		}
	}
	if best == "" {
		return FilterSpec{}, false
	}
	rest := s[len(best)+1:]
	op, val, _ := strings.Cut(rest, ".")
	if _, ok := FilterOps[op]; !ok || op == "search" {
		return FilterSpec{}, false
	}
	return FilterSpec{Col: best, Op: op, Val: val}, true
}

// FormatFilter is the inverse of ParseFilter.
func FormatFilter(f FilterSpec) string { return f.Col + "." + f.Op + "." + f.Val }

type sqlArgs []any

func (a *sqlArgs) add(v any) string {
	*a = append(*a, v)
	return "$" + strconv.Itoa(len(*a))
}

func colByName(cols []ColumnMeta, name string) *ColumnMeta {
	for i := range cols {
		if cols[i].Name == name {
			return &cols[i]
		}
	}
	return nil
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// buildWhere turns filters into a WHERE clause. Every value travels as an
// argument; column names are checked against the table and quoted.
func buildWhere(cols []ColumnMeta, fs []FilterSpec, args *sqlArgs) (string, error) {
	var parts []string
	for _, f := range fs {
		if f.Op == "search" {
			var ors []string
			ph := args.add("%" + likeEscape(f.Val) + "%")
			for _, c := range cols {
				ors = append(ors, pg.QuoteIdent(c.Name)+"::text ilike "+ph)
			}
			if len(ors) == 0 {
				continue
			}
			parts = append(parts, "("+strings.Join(ors, " or ")+")")
			continue
		}
		c := colByName(cols, f.Col)
		if c == nil {
			return "", fmt.Errorf("Column %q does not exist.", f.Col)
		}
		qc := pg.QuoteIdent(c.Name)
		switch f.Op {
		case "eq", "neq", "gt", "gte", "lt", "lte":
			parts = append(parts, qc+" "+FilterOps[f.Op]+" "+args.add(f.Val)+"::"+c.Type)
		case "like", "ilike":
			parts = append(parts, qc+"::text "+f.Op+" "+args.add(f.Val))
		case "is":
			switch strings.ToLower(f.Val) {
			case "null":
				parts = append(parts, qc+" is null")
			case "not null", "notnull":
				parts = append(parts, qc+" is not null")
			case "true", "false":
				parts = append(parts, qc+" is "+strings.ToLower(f.Val))
			default:
				return "", fmt.Errorf("Use null, not null, true or false after \"is\".")
			}
		case "in":
			var ph []string
			for _, v := range strings.Split(f.Val, ",") {
				ph = append(ph, args.add(strings.TrimSpace(v))+"::"+c.Type)
			}
			parts = append(parts, qc+" in ("+strings.Join(ph, ", ")+")")
		default:
			return "", fmt.Errorf("Unknown operator %q.", f.Op)
		}
	}
	if len(parts) == 0 {
		return "", nil
	}
	return " where " + strings.Join(parts, " and "), nil
}

// GridResult is the reply of GET db/grid.
type GridResult struct {
	Meta       *TableMeta   `json:"meta"`
	Rows       [][]*string  `json:"rows"`
	Keys       []string     `json:"keys"` // one JSON object per row that identifies it (primary key or ctid); empty when not editable
	Page       int          `json:"page"`
	Size       int          `json:"size"`
	HasMore    bool         `json:"has_more"`
	Total      int64        `json:"total"`       // valid when TotalKnown
	TotalKnown bool         `json:"total_known"` // false when the count timed out
	TotalExact bool         `json:"total_exact"` // false for a planner estimate
	Sort       []SortSpec   `json:"sort"`
	Filters    []FilterSpec `json:"filters"`
	Role       string       `json:"role"`
	UserID     string       `json:"user_id,omitempty"`
	Cut        bool         `json:"cut"`
	Error      *PGError     `json:"error,omitempty"` // the query failed (permission denied, bad filter value); Meta is still set
}

func (x *api) grid(w http.ResponseWriter, r *http.Request, p *project.Project) {
	q := r.URL.Query()
	schema, name := q.Get("schema"), q.Get("table")
	if schema == "" || name == "" {
		admin.WriteError(w, http.StatusBadRequest, "schema and table are required")
		return
	}
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	size, _ := strconv.Atoi(q.Get("size"))
	if size < 1 || size > 500 {
		size = 100
	}
	role := q.Get("role")
	if role == "" {
		role = "postgres"
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	ctx := r.Context()
	defer conn.Close(context.WithoutCancel(ctx))
	m, status, err := loadMeta(ctx, conn, schema, name)
	if err != nil {
		admin.WriteError(w, status, err.Error())
		return
	}
	res := &GridResult{Meta: m, Rows: [][]*string{}, Keys: []string{}, Page: page, Size: size, Role: role, UserID: q.Get("user"), Sort: []SortSpec{}, Filters: []FilterSpec{}}
	names := make([]string, len(m.Columns))
	for i, c := range m.Columns {
		names[i] = c.Name
	}
	for _, s := range ParseSort(q.Get("sort")) {
		if colByName(m.Columns, s.Col) != nil {
			res.Sort = append(res.Sort, s)
		}
	}
	for _, raw := range q["f"] {
		if f, ok := ParseFilter(raw, names); ok {
			res.Filters = append(res.Filters, f)
		}
	}
	if len(m.Columns) == 0 {
		admin.WriteJSON(w, http.StatusOK, res)
		return
	}
	var args sqlArgs
	where, err := buildWhere(m.Columns, res.Filters, &args)
	if err != nil {
		res.Error = &PGError{Message: err.Error()}
		admin.WriteJSON(w, http.StatusOK, res)
		return
	}
	if k := q.Get("key"); k != "" {
		// One row by its key (the Edit row sheet).
		if !m.Editable {
			admin.WriteError(w, http.StatusForbidden, schema+"."+name+" is read-only here.")
			return
		}
		kc, err := keyClause(m, k, &args)
		if err != nil {
			admin.WriteError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if where == "" {
			where = " where " + kc
		} else {
			where += " and " + kc
		}
	}
	sel := make([]string, 0, len(m.Columns)+1)
	for _, c := range m.Columns {
		sel = append(sel, "left("+pg.QuoteIdent(c.Name)+"::text, "+strconv.Itoa(maxCellChars+1)+")")
	}
	useCtid := m.Editable && len(m.PKCols) == 0
	if useCtid {
		sel = append(sel, "ctid::text")
	}
	var order []string
	for _, s := range res.Sort {
		order = append(order, pg.QuoteIdent(s.Col)+" "+s.Dir+" nulls last")
	}
	if len(m.PKCols) > 0 {
		for _, c := range m.PKCols {
			order = append(order, pg.QuoteIdent(c))
		}
	}
	orderSQL := ""
	if len(order) > 0 {
		orderSQL = " order by " + strings.Join(order, ", ")
	}
	from := " from " + pg.QuoteIdent(schema) + "." + pg.QuoteIdent(name)
	rowsSQL := "select " + strings.Join(sel, ", ") + from + where + orderSQL +
		" limit " + strconv.Itoa(size+1) + " offset " + strconv.Itoa((page-1)*size)
	countSQL := "select count(*)" + from + where

	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "set local statement_timeout = '15s'"); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := Impersonate(ctx, tx, role, q.Get("user")); err != nil {
		res.Error = toPGError(err)
		admin.WriteJSON(w, http.StatusOK, res)
		return
	}
	rows, err := tx.Query(ctx, rowsSQL, append([]any{pgx.QueryExecModeSimpleProtocol}, []any(args)...)...)
	if err != nil {
		res.Error = toPGError(err)
		admin.WriteJSON(w, http.StatusOK, res)
		return
	}
	ncols := len(m.Columns)
	pkIdx := make([]int, 0, len(m.PKCols))
	for _, pc := range m.PKCols {
		for i, c := range m.Columns {
			if c.Name == pc {
				pkIdx = append(pkIdx, i)
			}
		}
	}
	for rows.Next() {
		raw := rows.RawValues()
		row := make([]*string, ncols)
		for i := 0; i < ncols; i++ {
			if raw[i] != nil {
				s := string(raw[i])
				if len(s) > maxCellChars {
					s, res.Cut = cutUTF8(s, maxCellChars), true
				}
				row[i] = &s
			}
		}
		if m.Editable {
			key := map[string]string{}
			if useCtid {
				if len(raw) > ncols && raw[ncols] != nil {
					key["ctid"] = string(raw[ncols])
				}
			} else {
				for k, i := range pkIdx {
					if row[i] != nil {
						key[m.PKCols[k]] = *row[i]
					}
				}
			}
			kb, _ := json.Marshal(key)
			res.Keys = append(res.Keys, string(kb))
		}
		res.Rows = append(res.Rows, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		res.Rows, res.Keys = [][]*string{}, []string{}
		res.Error = toPGError(err)
		admin.WriteJSON(w, http.StatusOK, res)
		return
	}
	if len(res.Rows) > size {
		res.Rows, res.HasMore = res.Rows[:size], true
		if len(res.Keys) > size {
			res.Keys = res.Keys[:size]
		}
	}
	// The count. A big unfiltered table gets the planner estimate unless the
	// caller asks for the exact number. The count may time out: then the total stays unknown.
	est := m.EstRows
	if est < 0 {
		est = 0
	}
	if len(res.Filters) == 0 && role == "postgres" && est >= exactCountBelow && q.Get("exact") != "1" && m.kindCh != "f" {
		res.Total, res.TotalKnown = est, true
		admin.WriteJSON(w, http.StatusOK, res)
		return
	}
	if _, err := tx.Exec(ctx, "set local statement_timeout = '8s'"); err == nil {
		var n int64
		if err := tx.QueryRow(ctx, countSQL, append([]any{pgx.QueryExecModeSimpleProtocol}, []any(args)...)...).Scan(&n); err == nil {
			res.Total, res.TotalKnown, res.TotalExact = n, true, true
		}
	}
	admin.WriteJSON(w, http.StatusOK, res)
}
