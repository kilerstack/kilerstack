package panel

// SQL editor: page, run, result grid. The panel holds no logic: every action
// calls the admin API in internal/dbadmin (sql/exec, sql/snippets, sql/history,
// sql/activity).

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

const sqlPageSize = 50

// ---- sidebar data ----

type historyItem struct {
	ID    int64  `json:"id"`
	SQL   string `json:"sql"`
	OK    bool   `json:"ok"`
	MS    int    `json:"ms"`
	RanAt string `json:"ran_at"`
}

type sqlSnipView struct {
	ID       int64
	Name     string
	Favorite bool
	Active   bool
}

type sqlHistView struct {
	ID    int64
	Label string
	Title string
	OK    bool
	MS    int
	When  string
}

// sqlBar is the data of the query list in the context sidebar.
type sqlBar struct {
	Ref       string
	Mode      string
	CurID     int64
	Favorites []sqlSnipView
	Saved     []sqlSnipView
	History   []sqlHistView
	Total     int
}

func (c *Ctx) loadHistory() []historyItem {
	var h struct {
		History []historyItem `json:"history"`
	}
	if res := c.call(http.MethodGet, c.api("sql/history"), nil); res.OK() {
		_ = res.JSON(&h)
	}
	return h.History
}

func (c *Ctx) loadSnippets() []dbadmin.Snippet {
	var h struct {
		Snippets []dbadmin.Snippet `json:"snippets"`
	}
	if res := c.call(http.MethodGet, c.api("sql/snippets"), nil); res.OK() {
		_ = res.JSON(&h)
	}
	return h.Snippets
}

// firstLine is the first line of code or comment text, for list labels.
func firstLine(sql string) string {
	for _, l := range strings.Split(sql, "\n") {
		l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "-/*"))
		l = strings.TrimSpace(strings.TrimSuffix(l, "*/"))
		if l != "" {
			return l
		}
	}
	return ""
}

func sqlAgo(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + " min ago"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + " h ago"
	}
	return t.Local().Format("2006-01-02")
}

func (c *Ctx) sqlBar(mode string, cur int64) *sqlBar {
	b := &sqlBar{Ref: c.Proj.Ref, Mode: mode, CurID: cur}
	for _, s := range c.loadSnippets() {
		v := sqlSnipView{ID: s.ID, Name: s.Name, Favorite: s.Favorite, Active: s.ID == cur}
		b.Total++
		if s.Favorite {
			b.Favorites = append(b.Favorites, v)
		}
		b.Saved = append(b.Saved, v)
	}
	for _, h := range c.loadHistory() {
		b.History = append(b.History, sqlHistView{ID: h.ID, Label: cut(firstLine(h.SQL), 44), Title: cut(h.SQL, 300), OK: h.OK, MS: h.MS, When: sqlAgo(h.RanAt)})
	}
	return b
}

// deriveName names a new saved query after its first line.
func deriveName(sql string) string {
	n := cut(firstLine(sql), 60)
	if n == "" {
		return "Untitled query"
	}
	return strings.ToUpper(n[:1]) + n[1:]
}

// ---- pages ----

type sqlPage struct {
	Mode      string // editor, templates, examples, activity
	Ref       string
	Bar       *sqlBar
	Key       string // tab key of the opened source
	SrcKind   string // snippet, template, example, history, sql, new, ""
	SrcID     int64
	Name      string
	SQL       string
	Given     bool // the URL named a source
	Role      string
	UserID    string
	LimitSel  string
	RunID     string
	Templates []sqlSample
	Examples  []sqlSample
	Act       *sqlActView
	Notice    string
}

func validRoleName(r string) bool {
	for _, x := range dbadmin.Roles {
		if x == r {
			return true
		}
	}
	return false
}

func (p *Panel) sqlView(c *Ctx, mode string) (*View, *sqlPage) {
	title := map[string]string{"editor": "SQL Editor", "templates": "SQL templates", "examples": "SQL examples", "activity": "Running queries"}[mode]
	v := c.newView(title, "sql")
	v.Crumb, v.Section = title, "sql"
	d := &sqlPage{Mode: mode, Ref: c.Proj.Ref, RunID: randHex(6), Role: "postgres", LimitSel: "100"}
	if r := c.Q("role"); validRoleName(r) {
		d.Role = r
		d.UserID = c.Q("user_id")
	}
	if l := c.Q("limit"); l == "100" || l == "500" || l == "1000" || l == "none" {
		d.LimitSel = l
	}
	v.Data = d
	return v, d
}

func (p *Panel) sqlPage(c *Ctx) {
	v, d := p.sqlView(c, "editor")
	if id, _ := strconv.ParseInt(c.Q("id"), 10, 64); id > 0 {
		var s dbadmin.Snippet
		if res := c.call(http.MethodGet, c.api("sql/snippets/"+strconv.FormatInt(id, 10)), nil); res.OK() && res.JSON(&s) == nil {
			d.SrcKind, d.SrcID, d.Name, d.SQL, d.Key, d.Given = "snippet", s.ID, s.Name, s.SQL, "s"+strconv.FormatInt(s.ID, 10), true
		} else {
			d.Notice = "That saved query does not exist. It may have been deleted."
		}
	}
	if !d.Given {
		switch {
		case c.Q("template") != "":
			if s := findSample(sqlTemplates, c.Q("template")); s != nil {
				d.SrcKind, d.Name, d.SQL, d.Given = "template", s.Title, s.SQL, true
			}
		case c.Q("example") != "":
			if s := findSample(sqlExamples, c.Q("example")); s != nil {
				d.SrcKind, d.Name, d.SQL, d.Given = "example", s.Title, s.SQL, true
			}
		case c.Q("history") != "":
			hid, _ := strconv.ParseInt(c.Q("history"), 10, 64)
			for _, h := range c.loadHistory() {
				if h.ID == hid {
					d.SrcKind, d.SQL, d.Given = "history", h.SQL, true
				}
			}
		case c.R.URL.Query().Has("sql"):
			d.SrcKind, d.SQL, d.Given = "sql", c.Q("sql"), true
		case c.Q("new") != "":
			d.SrcKind, d.Given = "new", true
		}
		if d.Given {
			d.Key = "t" + randHex(4)
		}
	}
	d.Bar = c.sqlBar("editor", d.SrcID)
	c.Render("sql", v)
}

func (p *Panel) sqlTemplatesPage(c *Ctx) {
	v, d := p.sqlView(c, "templates")
	d.Templates = sqlTemplates
	d.Bar = c.sqlBar("templates", 0)
	c.Render("sql", v)
}

func (p *Panel) sqlExamplesPage(c *Ctx) {
	v, d := p.sqlView(c, "examples")
	d.Examples = sqlExamples
	d.Bar = c.sqlBar("examples", 0)
	c.Render("sql", v)
}

// ---- run ----

type sqlStmtView struct {
	N        int
	SQL      string
	Tag      string
	MS       int64
	OK       bool
	Elevated bool
	HasRows  bool
	Rows     int
	Cur      bool
	Href     string
}

type sqlErr struct {
	N       int
	Message string
	Code    string
	Detail  string
	Hint    string
	Line    int
	Col     int
}

type sqlResult struct {
	Ref        string
	ID         string
	Fail       string
	OK         bool
	MS         int64
	Role       string
	LimitLabel string
	Warnings   []string
	Stmts      []sqlStmtView
	Cur        int
	Err        *sqlErr
	// NeedsElevate: a statement hit "permission denied" as postgres. The page then offers a confirmed run as supabase_admin.
	NeedsElevate  bool
	ElevateFields map[string]string
	RolledBack    bool
	Reloaded      bool
	Elevated      bool
	Summary       string
	HasTable      bool
	Rows          *sqlRows
	NewRunID      string
	Bar           *sqlBar
}

type sqlRows struct {
	ID        string
	Ref       string
	Stmt      int
	Columns   []dbadmin.Column
	Rows      [][]*string
	Total     int
	Truncated bool
	Page      int
	Pager     map[string]any
	Tag       string
	MS        int64
	KeptNote  string
}

func limitFromForm(s string) int {
	switch s {
	case "":
		return 0
	case "none", "0":
		return dbadmin.NoLimit
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func limitLabel(n int) string {
	if n >= dbadmin.MaxExecRows {
		return "no row limit"
	}
	return "limit " + thousands(n) + " rows"
}

// sqlFields are the form fields of one run. The danger dialog carries all of them.
func (c *Ctx) sqlFields() map[string]string {
	m := map[string]string{}
	for _, k := range []string{"sql", "sel", "sel_line", "role", "user_id", "limit", "rollback", "run_id", "elevate"} {
		m[k] = c.Raw(k)
	}
	return m
}

func (p *Panel) sqlRun(c *Ctx) {
	text := c.Raw("sel")
	selLine := 1
	if strings.TrimSpace(text) == "" {
		text = c.Raw("sql")
	} else if n, err := strconv.Atoi(c.F("sel_line")); err == nil && n > 1 {
		selLine = n
	}
	role, user, runID := c.F("role"), c.F("user_id"), c.F("run_id")
	if strings.TrimSpace(text) == "" {
		c.Frag("sql", "sql-result", &sqlResult{Fail: "The editor is empty. Type a statement and run it."})
		return
	}
	if c.F("ack") != "1" {
		if ck, err := c.R.Cookie("gb_sqlack"); err != nil || ck.Value != "1" {
			if items := dbadmin.DangerItems(text); len(items) > 0 {
				warns := make([]string, 0, len(items))
				for _, it := range items {
					warns = append(warns, it.Msg)
				}
				title := "Run " + items[0].Title + "?"
				if len(items) > 1 {
					title = "Run " + strconv.Itoa(len(items)) + " risky statements?"
				}
				c.W.Header().Set("HX-Retarget", "#modal-root")
				c.W.Header().Set("HX-Reswap", "innerHTML")
				c.Frag("sql", "danger-dialog", map[string]any{"Ref": c.Proj.Ref, "Warns": warns, "Title": title, "Fields": c.sqlFields(),
					"Rollback": c.F("rollback") == "1"})
				return
			}
		}
	} else {
		c.Trigger("closeModal", "")
		if c.F("noask") != "" {
			http.SetCookie(c.W, &http.Cookie{Name: "gb_sqlack", Value: "1", Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: admin.IsSecure(c.R)})
		}
	}
	res := c.call(http.MethodPost, c.api("sql/exec"), map[string]any{"sql": text, "role": role, "user_id": user, "run_id": runID,
		"limit": limitFromForm(c.F("limit")), "rollback": c.F("rollback") == "1", "elevate": c.F("elevate") == "1"})
	if !res.OK() {
		c.FragStatus(http.StatusOK, "", "", "sql", "sql-result", &sqlResult{Fail: res.Message(), NewRunID: randHex(6), Bar: c.sqlBar("editor", 0), Ref: c.Proj.Ref})
		return
	}
	var run dbadmin.ExecResult
	if err := res.JSON(&run); err != nil {
		c.Frag("sql", "sql-result", &sqlResult{Fail: err.Error()})
		return
	}
	if selLine > 1 { // an error position counts from the start of the selection
		for i := range run.Statements {
			if e := run.Statements[i].Error; e != nil && e.Line > 0 {
				e.Line += selLine - 1
			}
		}
	}
	id := p.res.put(c.Proj.Ref, &run)
	out := p.sqlResultView(c.Proj.Ref, id, &run, -1, 1)
	if out.NeedsElevate {
		out.ElevateFields = c.sqlFields()
		out.ElevateFields["elevate"] = "1"
	}
	out.NewRunID = randHex(6)
	out.Bar = c.sqlBar("editor", 0)
	c.Frag("sql", "sql-result", out)
}

// sqlResultView builds the result area. stmt is the 0-based statement whose
// rows show; -1 picks the last statement that returned rows.
func (p *Panel) sqlResultView(ref, id string, run *dbadmin.ExecResult, stmt, page int) *sqlResult {
	if stmt < 0 || stmt >= len(run.Statements) {
		stmt = -1
		for i, s := range run.Statements {
			if s.HasRows {
				stmt = i
			}
		}
	}
	out := &sqlResult{Ref: ref, ID: id, OK: run.OK, MS: run.MS, Role: run.Role, Warnings: run.Warnings, Reloaded: run.SchemaReloaded,
		RolledBack: run.RolledBack, LimitLabel: limitLabel(run.Limit)}
	for i, s := range run.Statements {
		sv := sqlStmtView{N: i + 1, SQL: cut(strings.Join(strings.Fields(s.SQL), " "), 70), Tag: s.Tag, MS: s.MS, OK: s.Error == nil, Elevated: s.Elevated,
			HasRows: s.HasRows, Rows: s.Total, Cur: i == stmt}
		sv.Href = "/projects/" + pathEsc(ref) + "/sql/result?id=" + id + "&stmt=" + strconv.Itoa(i)
		out.Stmts = append(out.Stmts, sv)
		out.Elevated = out.Elevated || s.Elevated
		if s.Error != nil && out.Err == nil {
			e := s.Error
			out.Err = &sqlErr{N: i + 1, Message: e.Message, Code: e.Code, Detail: e.Detail, Hint: e.Hint, Line: e.Line, Col: e.Column}
			out.NeedsElevate = s.NeedsElevate
		}
	}
	if stmt >= 0 {
		out.Cur = stmt + 1
		s := run.Statements[stmt]
		if s.HasRows {
			out.HasTable = true
			out.Rows = p.rowsPage(ref, id, run, stmt, page)
		}
	}
	switch {
	case out.Err != nil:
		out.Summary = "Failed"
	case out.HasTable && run.Statements[stmt].TotalIsLowerBound:
		out.Summary = thousands(len(run.Statements[stmt].Rows)) + "+ rows"
	case out.HasTable:
		out.Summary = thousands(run.Statements[stmt].Total) + " " + plural(run.Statements[stmt].Total, "row", "rows")
	case stmt < 0 && len(run.Statements) > 0:
		out.Summary = run.Statements[len(run.Statements)-1].Tag
	}
	return out
}

func (p *Panel) rowsPage(ref, id string, run *dbadmin.ExecResult, idx, page int) *sqlRows {
	s := run.Statements[idx]
	if page < 1 {
		page = 1
	}
	lo := (page - 1) * sqlPageSize
	if lo > len(s.Rows) {
		lo = 0
		page = 1
	}
	hi := min(lo+sqlPageSize, len(s.Rows))
	base := "/projects/" + pathEsc(ref) + "/sql/result?part=rows&id=" + id + "&stmt=" + strconv.Itoa(idx) + "&page="
	note := ""
	if s.Truncated {
		note = "Showing the first " + thousands(len(s.Rows)) + " of " + thousands(s.Total) + " rows. "
		if s.TotalIsLowerBound {
			note = "Showing the first " + thousands(len(s.Rows)) + " rows. The query was stopped when the row limit was full, so the total is not known. "
		}
		if s.ByteCapped {
			note += "Truncated: the result holds more than " + humanBytes(dbadmin.StatementBytes) + " of text, so the editor keeps only the first rows. Select fewer or shorter columns."
		} else if run.Limit >= dbadmin.MaxExecRows {
			note += "The editor keeps at most " + thousands(dbadmin.MaxExecRows) + " rows."
		} else {
			note += "Row limit is " + thousands(run.Limit) + ". Raise it in the toolbar to see more."
		}
	}
	return &sqlRows{ID: id, Ref: ref, Stmt: idx, Columns: s.Columns, Rows: s.Rows[lo:hi], Total: s.Total, Truncated: s.Truncated, Page: page, Tag: s.Tag, MS: s.MS, KeptNote: note,
		Pager: map[string]any{"Page": page, "Size": sqlPageSize, "Count": hi - lo, "HasMore": hi < len(s.Rows), "Total": len(s.Rows),
			"Prev": base + strconv.Itoa(page-1), "Next": base + strconv.Itoa(page+1), "Target": "#sql-rows", "Swap": "outerHTML"}}
}

func (p *Panel) sqlResultPage(c *Ctx) {
	e := p.res.get(c.Q("id"), c.Proj.Ref)
	if e == nil {
		c.Frag("sql", "sql-rows-gone", nil)
		return
	}
	stmt, _ := strconv.Atoi(c.Q("stmt"))
	page, _ := strconv.Atoi(c.Q("page"))
	if c.Q("part") == "rows" {
		if stmt < 0 || stmt >= len(e.run.Statements) || !e.run.Statements[stmt].HasRows {
			c.Frag("sql", "sql-rows-gone", nil)
			return
		}
		c.Frag("sql", "sql-rows", p.rowsPage(c.Proj.Ref, c.Q("id"), e.run, stmt, page))
		return
	}
	c.Frag("sql", "sql-result-body", p.sqlResultView(c.Proj.Ref, c.Q("id"), e.run, stmt, page))
}

func (p *Panel) sqlCancel(c *Ctx) {
	c.call(http.MethodPost, c.api("sql/cancel"), map[string]any{"run_id": c.F("run_id")})
	c.W.WriteHeader(http.StatusNoContent)
}

func (c *Ctx) sqlURL(q url.Values) string {
	u := "/projects/" + pathEsc(c.Proj.Ref) + "/sql"
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}
