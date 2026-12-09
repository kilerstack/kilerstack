package dbadmin

// Table Editor admin API, part 4: export.
//
//	GET /api/admin/projects/{ref}/db/export ?schema=&table=&format=csv|json|sql&key={json} (repeat, optional)
//
// The answer is a file download. Without keys the whole table goes out (up to
// exportMaxRows rows); with keys only those rows.

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

const exportMaxRows = 200000

func (x *api) export(w http.ResponseWriter, r *http.Request, p *project.Project) {
	q := r.URL.Query()
	schema, name, format := q.Get("schema"), q.Get("table"), q.Get("format")
	if format != "csv" && format != "json" && format != "sql" {
		admin.WriteError(w, http.StatusBadRequest, "format must be csv, json or sql")
		return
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
	if len(m.Columns) == 0 {
		admin.WriteError(w, http.StatusUnprocessableEntity, "The table has no columns.")
		return
	}
	var args sqlArgs
	where := ""
	if keys := q["key"]; len(keys) > 0 {
		if !m.Editable || len(keys) > 5000 {
			admin.WriteError(w, http.StatusBadRequest, "These rows cannot be selected by key.")
			return
		}
		var ors []string
		for _, k := range keys {
			kc, err := keyClause(m, k, &args)
			if err != nil {
				admin.WriteError(w, http.StatusUnprocessableEntity, err.Error())
				return
			}
			ors = append(ors, "("+kc+")")
		}
		where = " where " + strings.Join(ors, " or ")
	}
	sel := make([]string, len(m.Columns))
	for i, c := range m.Columns {
		sel[i] = pg.QuoteIdent(c.Name) + "::text"
	}
	order := ""
	if len(m.PKCols) > 0 {
		qs := make([]string, len(m.PKCols))
		for i, c := range m.PKCols {
			qs[i] = pg.QuoteIdent(c)
		}
		order = " order by " + strings.Join(qs, ", ")
	}
	sql := "select " + strings.Join(sel, ", ") + " from " + pg.QuoteIdent(schema) + "." + pg.QuoteIdent(name) + where + order +
		" limit " + strconv.Itoa(exportMaxRows)
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	_, _ = tx.Exec(ctx, "set local statement_timeout = '120s'")
	// Know before the first byte whether the cap cuts the table, so the file name can say so.
	var capped bool
	countSQL := "select count(*) > " + strconv.Itoa(exportMaxRows) + " from (select 1 from " + pg.QuoteIdent(schema) + "." + pg.QuoteIdent(name) + where +
		" limit " + strconv.Itoa(exportMaxRows+1) + ") t"
	if err := tx.QueryRow(ctx, countSQL, append([]any{pgx.QueryExecModeSimpleProtocol}, []any(args)...)...).Scan(&capped); err != nil {
		admin.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": toPGError(err).Message})
		return
	}
	rows, err := tx.Query(ctx, sql, append([]any{pgx.QueryExecModeSimpleProtocol}, []any(args)...)...)
	if err != nil {
		admin.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": toPGError(err).Message})
		return
	}
	defer rows.Close()

	ct, ext := "text/csv; charset=utf-8", "csv"
	switch format {
	case "json":
		ct, ext = "application/json; charset=utf-8", "json"
	case "sql":
		ct, ext = "application/sql; charset=utf-8", "sql"
	}
	w.Header().Set("Content-Type", ct)
	fname := safeFileName(name)
	if capped {
		fname += "-first-" + strconv.Itoa(exportMaxRows) + "-rows"
		w.Header().Set("X-Export-Truncated", strconv.Itoa(exportMaxRows))
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+fname+"."+ext+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	var buf bytes.Buffer
	flush := func() {
		_, _ = w.Write(buf.Bytes())
		buf.Reset()
	}
	cw := csv.NewWriter(&buf)
	switch format {
	case "csv":
		hdr := make([]string, len(m.Columns))
		for i, c := range m.Columns {
			hdr[i] = c.Name
		}
		_ = cw.Write(hdr)
	case "json":
		buf.WriteString("[")
	}
	colList := make([]string, len(m.Columns))
	for i, c := range m.Columns {
		colList[i] = pg.QuoteIdent(c.Name)
	}
	insertHead := "insert into " + pg.QuoteIdent(schema) + "." + pg.QuoteIdent(name) + " (" + strings.Join(colList, ", ") + ") values ("
	n := 0
	for rows.Next() {
		raw := rows.RawValues()
		switch format {
		case "csv":
			rec := make([]string, len(raw))
			for i, v := range raw {
				if v != nil {
					rec[i] = CSVSafe(string(v))
				}
			}
			_ = cw.Write(rec)
			cw.Flush()
		case "json":
			if n > 0 {
				buf.WriteString(",\n")
			} else {
				buf.WriteString("\n")
			}
			buf.WriteString("  {")
			for i, v := range raw {
				if i > 0 {
					buf.WriteString(", ")
				}
				kb, _ := json.Marshal(m.Columns[i].Name)
				buf.Write(kb)
				buf.WriteString(": ")
				buf.WriteString(jsonCell(m.Columns[i].Base, v))
			}
			buf.WriteString("}")
		case "sql":
			buf.WriteString(insertHead)
			for i, v := range raw {
				if i > 0 {
					buf.WriteString(", ")
				}
				buf.WriteString(sqlCell(m.Columns[i].Base, v))
			}
			buf.WriteString(");\n")
		}
		n++
		if buf.Len() > 1<<16 {
			flush()
		}
	}
	if rows.Err() != nil {
		// A timeout or a lost connection: break the download, so the browser shows it failed
		// instead of saving a well-formed but partial file.
		panic(http.ErrAbortHandler)
	}
	if format == "json" {
		if n > 0 {
			buf.WriteString("\n")
		}
		buf.WriteString("]\n")
	}
	cw.Flush()
	flush()
}

func safeFileName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "table"
	}
	return b.String()
}

// jsonCell writes a text value as the JSON type that fits the column.
func jsonCell(base string, v []byte) string {
	if v == nil {
		return "null"
	}
	s := string(v)
	switch base {
	case "bool":
		if s == "t" || s == "true" {
			return "true"
		}
		if s == "f" || s == "false" {
			return "false"
		}
	case "number":
		if json.Valid(v) {
			return s
		}
	case "json":
		if json.Valid(v) {
			return s
		}
	}
	b, _ := json.Marshal(s)
	return string(b)
}

// sqlCell writes a text value as a SQL literal.
func sqlCell(base string, v []byte) string {
	if v == nil {
		return "null"
	}
	s := string(v)
	switch base {
	case "bool":
		if s == "t" {
			return "true"
		}
		if s == "f" {
			return "false"
		}
	case "number":
		if json.Valid(v) {
			return s
		}
	}
	return pg.QuoteLiteral(s)
}
