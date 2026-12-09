package panel

import (
	"html"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

const teCellShow = 160

func (p *Panel) loadGrid(c *Ctx, d *tablesData) {
	s := d.S
	m := d.Meta
	for attempt := 0; ; attempt++ {
		q := url.Values{}
		q.Set("schema", s.Schema)
		q.Set("table", s.Table)
		q.Set("page", strconv.Itoa(s.Page))
		q.Set("size", strconv.Itoa(s.Size))
		q.Set("role", s.Role)
		if s.UID != "" {
			q.Set("user", s.UID)
		}
		if len(s.Sort) > 0 {
			q.Set("sort", dbadmin.FormatSort(s.Sort))
		}
		for _, f := range s.F {
			q.Add("f", f)
		}
		if s.Exact {
			q.Set("exact", "1")
		}
		res := c.call(http.MethodGet, c.api("db/grid?"+q.Encode()), nil)
		if !res.OK() {
			d.Banner = &Banner{Kind: "error", Title: "Could not read rows.", Detail: res.Message(), Retry: s.URL(), Target: "#te-view"}
			return
		}
		g := &dbadmin.GridResult{}
		_ = res.JSON(g)
		// A page past the end shows the last page, not an empty table.
		if len(g.Rows) == 0 && s.Page > 1 && attempt == 0 && g.Error == nil {
			last := 1
			if g.TotalKnown && g.Total > 0 {
				last = int((g.Total + int64(s.Size) - 1) / int64(s.Size))
			}
			if last < s.Page {
				s.Page = last
				continue
			}
		}
		d.Grid = g
		break
	}
	g := d.Grid
	if g.Error != nil {
		d.Banner = &Banner{Kind: "error", Title: gridErrTitle(s, g.Error), Detail: g.Error.Message}
		if g.Error.Hint != "" {
			d.Banner.Detail += " " + g.Error.Hint
		}
	}
	for _, col := range m.Columns {
		tc := teCol{ColumnMeta: col}
		for i, x := range s.Sort {
			if x.Col == col.Name {
				tc.SortDir, tc.SortN = x.Dir, i+1
			}
		}
		d.Cols = append(d.Cols, tc)
	}
	for i, row := range g.Rows {
		rv := teRowView{}
		if i < len(g.Keys) {
			rv.Key = g.Keys[i]
		}
		for _, cell := range row {
			if cell == nil {
				rv.Cells = append(rv.Cells, teCell{Null: true})
				continue
			}
			t := *cell
			tc := teCell{Text: strings.NewReplacer("\r", " ", "\n", " ").Replace(cut(t, teCellShow))}
			if len([]rune(t)) > teCellShow {
				tc.Full = t
			}
			rv.Cells = append(rv.Cells, tc)
		}
		d.Rows = append(d.Rows, rv)
	}
	for i := 0; i < dbadmin.GridSortMax; i++ {
		r := teSortRow{N: i + 1, Dir: "asc"}
		if i < len(s.Sort) {
			r.Col, r.Dir = s.Sort[i].Col, s.Sort[i].Dir
		}
		d.Sorts = append(d.Sorts, r)
	}
	// Pager.
	d.PageCount = 1
	switch {
	case g.TotalKnown:
		d.Total = thousands(g.Total)
		if !g.TotalExact {
			d.Total = "~" + d.Total
			d.CountNote = "estimate"
		}
		d.PageCount = int((g.Total + int64(s.Size) - 1) / int64(s.Size))
		if d.PageCount < 1 {
			d.PageCount = 1
		}
	default:
		d.Total = ""
		d.PageCount = s.Page
		if g.HasMore {
			d.PageCount = s.Page + 1
		}
	}
	if s.Page > 1 {
		d.PrevURL = s.With("page", strconv.Itoa(s.Page-1))
	}
	if g.HasMore || (g.TotalKnown && s.Page < d.PageCount) {
		d.NextURL = s.With("page", strconv.Itoa(s.Page+1))
	}
	if s.Role == "authenticated" && s.UID != "" {
		d.UserLabel = c.userLabel(s.UID)
	}
}

func gridErrTitle(s *teState, e *dbadmin.PGError) string {
	if e.Code == "42501" || strings.Contains(e.Message, "permission denied") {
		if s.Role != "postgres" {
			return "Role " + s.Role + " cannot read this table."
		}
		return "Permission denied."
	}
	return "Could not read rows."
}

// ---- Definition view: light SQL colors ----

var sqlTok = regexp.MustCompile(`'(?:[^']|'')*'|"(?:[^"]|"")*"|--.*|[A-Za-z_][A-Za-z0-9_]*|\d+(?:\.\d+)?|.`)

var sqlKeywords = map[string]bool{}
var sqlTypes = map[string]bool{}

func init() {
	for _, k := range strings.Fields(`create table view materialized foreign alter add drop column constraint primary key unique foreign references check default not null
		on delete update cascade restrict set no action enable disable row level security policy as for to using with index btree gin gist hash
		where and or in is true false comment publication select from insert into values generated always identity stored restrictive permissive
		all only if exists grant revoke using unlogged temporary`) {
		sqlKeywords[k] = true
	}
	for _, k := range strings.Fields(`uuid text integer int int2 int4 int8 bigint smallint boolean bool numeric decimal real double precision character varying char varchar
		timestamp timestamptz time date interval json jsonb bytea serial bigserial float4 float8 inet cidr point vector tsvector zone`) {
		sqlTypes[k] = true
	}
}

// highlightSQL returns one HTML string per line. Every token goes through
// html.EscapeString, so the text cannot break out of its span.
func highlightSQL(src string) []template.HTML {
	var out []template.HTML
	for _, line := range strings.Split(strings.TrimRight(src, "\n"), "\n") {
		var b strings.Builder
		for _, tok := range sqlTok.FindAllString(line, -1) {
			esc := html.EscapeString(tok)
			switch {
			case strings.HasPrefix(tok, "--"):
				b.WriteString(`<span class="sx-c">` + esc + `</span>`)
			case tok[0] == '\'':
				b.WriteString(`<span class="sx-s">` + esc + `</span>`)
			case tok[0] >= '0' && tok[0] <= '9':
				b.WriteString(`<span class="sx-n">` + esc + `</span>`)
			case sqlKeywords[strings.ToLower(tok)]:
				b.WriteString(`<span class="sx-k">` + esc + `</span>`)
			case sqlTypes[strings.ToLower(tok)]:
				b.WriteString(`<span class="sx-t">` + esc + `</span>`)
			default:
				b.WriteString(esc)
			}
		}
		out = append(out, template.HTML(b.String()))
	}
	return out
}
