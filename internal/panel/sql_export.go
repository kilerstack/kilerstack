package panel

// Copy or download a result as CSV, JSON or Markdown. The result comes from
// the short-lived cache of the run, so the query does not run again.

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

func (p *Panel) sqlExport(c *Ctx) {
	e := p.res.get(c.Q("id"), c.Proj.Ref)
	if e == nil {
		c.Text(http.StatusNotFound, "The result expired. Run the query again.")
		return
	}
	stmt := -1
	if v := c.Q("stmt"); v != "" {
		stmt, _ = strconv.Atoi(v)
	} else {
		for i, s := range e.run.Statements {
			if s.HasRows {
				stmt = i
			}
		}
	}
	if stmt < 0 || stmt >= len(e.run.Statements) || !e.run.Statements[stmt].HasRows {
		c.Text(http.StatusNotFound, "That statement returned no rows.")
		return
	}
	s := e.run.Statements[stmt]
	var body []byte
	var ctype, ext string
	switch c.Q("fmt") {
	case "json":
		body, ctype, ext = resultJSON(s), "application/json; charset=utf-8", "json"
	case "md":
		body, ctype, ext = []byte(resultMarkdown(s)), "text/markdown; charset=utf-8", "md"
	default:
		body, ctype, ext = resultCSV(s), "text/csv; charset=utf-8", "csv"
	}
	h := c.W.Header()
	h.Set("Content-Type", ctype)
	if c.Q("dl") == "1" {
		h.Set("Content-Disposition", `attachment; filename="results.`+ext+`"`)
	}
	_, _ = c.W.Write(body)
}

func resultCSV(s dbadmin.StatementResult) []byte {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	hdr := make([]string, len(s.Columns))
	for i, col := range s.Columns {
		hdr[i] = col.Name
	}
	_ = w.Write(hdr)
	for _, r := range s.Rows {
		rec := make([]string, len(r))
		for i, v := range r {
			if v != nil {
				rec[i] = dbadmin.CSVSafe(*v)
			}
		}
		_ = w.Write(rec)
	}
	w.Flush()
	return buf.Bytes()
}

// jsonValue gives a cell its JSON type: numbers, booleans and JSON values stay
// themselves, everything else is text. A number that float64 cannot hold exactly stays text.
func jsonValue(typ string, v *string) any {
	if v == nil {
		return nil
	}
	s := *v
	switch typ {
	case "int2", "int4", "int8", "oid", "float4", "float8", "numeric":
		if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && len(strings.TrimLeft(s, "-")) <= 15 {
			return json.Number(s)
		}
	case "bool":
		switch s {
		case "t", "true":
			return true
		case "f", "false":
			return false
		}
	case "json", "jsonb":
		if json.Valid([]byte(s)) {
			return json.RawMessage(s)
		}
	}
	return s
}

func resultJSON(s dbadmin.StatementResult) []byte {
	var buf bytes.Buffer
	buf.WriteString("[")
	for i, r := range s.Rows {
		if i > 0 {
			buf.WriteString(",")
		}
		buf.WriteString("\n  {")
		for j, col := range s.Columns {
			if j > 0 {
				buf.WriteString(", ")
			}
			k, _ := json.Marshal(col.Name)
			var v *string
			if j < len(r) {
				v = r[j]
			}
			val, err := json.Marshal(jsonValue(col.Type, v))
			if err != nil {
				val, _ = json.Marshal(v)
			}
			buf.Write(k)
			buf.WriteString(": ")
			buf.Write(val)
		}
		buf.WriteString("}")
	}
	if len(s.Rows) > 0 {
		buf.WriteString("\n")
	}
	buf.WriteString("]\n")
	return buf.Bytes()
}

// Markdown tables allow raw HTML, so < and > are escaped; a line break becomes <br> after that.
var mdEsc = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "|", `\|`, "\r\n", "<br>", "\n", "<br>", "\r", "")

func resultMarkdown(s dbadmin.StatementResult) string {
	var b strings.Builder
	b.WriteString("|")
	for _, col := range s.Columns {
		b.WriteString(" " + mdEsc.Replace(col.Name) + " |")
	}
	b.WriteString("\n|")
	for range s.Columns {
		b.WriteString(" --- |")
	}
	b.WriteString("\n")
	for _, r := range s.Rows {
		b.WriteString("|")
		for _, v := range r {
			if v == nil {
				b.WriteString(" NULL |")
			} else {
				b.WriteString(" " + mdEsc.Replace(*v) + " |")
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}
