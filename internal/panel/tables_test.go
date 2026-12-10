package panel

import (
	"net/url"
	"strings"
	"testing"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

func TestParseFilterText(t *testing.T) {
	cols := []string{"id", "name", "created_at"}
	cases := map[string]string{
		"id > 5":               "id.gt.5",
		"ID>=5":                "id.gte.5",
		"name = 'Bob'":         "name.eq.Bob",
		"name ilike %bo%":      "name.ilike.%bo%",
		"name is NULL":         "name.is.null",
		"name is not null":     "name.is.not null",
		"created_at < 2024-01": "created_at.lt.2024-01",
		`"name" != x`:          "name.neq.x",
		"id in 1,2,3":          "id.in.1,2,3",
		"hello world":          "*.search.hello world",
		"unknown = 3":          "*.search.unknown = 3",
		"":                     "",
	}
	for in, want := range cases {
		if got := parseFilterText(in, cols); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestTeStateURLs(t *testing.T) {
	s := &teState{Ref: "abc", Schema: "public", Table: "words", Open: []string{"words", "cats"}, View: "data", Page: 3, Size: 100, Role: "postgres",
		Sort: []dbadmin.SortSpec{{Col: "id", Dir: "desc"}}, F: []string{"id.gt.5", "name.eq.a&b"}}
	u, err := url.Parse(s.URL())
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Path != "/projects/abc/tables" || q.Get("table") != "words" || q.Get("open") != "words,cats" || q.Get("page") != "3" || q.Get("sort") != "id:desc" {
		t.Errorf("url: %s", s.URL())
	}
	if f := q["f"]; len(f) != 2 || f[1] != "name.eq.a&b" {
		t.Errorf("filters: %v", f)
	}
	// Changing anything but the page starts at page 1.
	if strings.Contains(s.With("sort", ""), "page=") {
		t.Error("With must reset the page")
	}
	if !strings.Contains(s.With("page", "4"), "page=4") {
		t.Error("With page must keep the page")
	}
	// Nav keeps tabs and role, drops sort and filters.
	n := s.Nav("cats")
	if strings.Contains(n, "sort=") || strings.Contains(n, "f=") || !strings.Contains(n, "table=cats") || !strings.Contains(n, "open=") {
		t.Errorf("nav: %s", n)
	}
	if c := s.CloseTab("words"); !strings.Contains(c, "table=cats") || strings.Contains(c, "open=words") {
		t.Errorf("close tab: %s", c)
	}
	if c := (&teState{Ref: "abc", Schema: "public", Table: "cats", Open: []string{"cats"}, Size: 100, View: "data", Role: "postgres"}).CloseTab("cats"); strings.Contains(c, "table=") {
		t.Errorf("closing the last tab must clear the table: %s", c)
	}
	r := s.WithRole("authenticated", "0000")
	if !strings.Contains(r, "role=authenticated") || !strings.Contains(r, "uid=0000") || strings.Contains(r, "page=") {
		t.Errorf("role: %s", r)
	}
	if strings.Contains(s.WithRole("anon", "x"), "uid=") == false {
		// uid is only kept for authenticated by the parser; the URL builder writes what it is given
		t.Log("uid is dropped when parsing a non-authenticated role")
	}
	var hidden []string
	for _, h := range s.Hidden("page") {
		hidden = append(hidden, h.Name)
	}
	if strings.Contains(strings.Join(hidden, ","), "page") || !strings.Contains(strings.Join(hidden, ","), "f,f") {
		t.Errorf("hidden: %v", hidden)
	}
}

func TestHighlightSQLEscapes(t *testing.T) {
	lines := highlightSQL("create table \"a<b\" (x text default '<script>alert(1)</script>'); -- c & d\nselect 1;")
	if len(lines) != 2 {
		t.Fatalf("lines: %d", len(lines))
	}
	all := string(lines[0]) + string(lines[1])
	if strings.Contains(all, "<script>") || strings.Contains(all, "<b") && !strings.Contains(all, "&lt;b") {
		t.Errorf("not escaped: %s", all)
	}
	if !strings.Contains(string(lines[0]), `<span class="sx-k">create</span>`) || !strings.Contains(string(lines[0]), `sx-c`) {
		t.Errorf("tokens: %s", lines[0])
	}
}

func TestFilterLabel(t *testing.T) {
	cols := []string{"id", "name"}
	if got := filterLabel("id.gte.3", cols); got != "id >= 3" {
		t.Error(got)
	}
	if got := filterLabel("*.search.x", cols); !strings.Contains(got, "any column") {
		t.Error(got)
	}
}

func TestDDLError(t *testing.T) {
	ok := &dbadmin.ExecResult{RunResult: dbadmin.RunResult{OK: true, Statements: []dbadmin.StatementResult{{SQL: "a"}}}}
	if got := ddlError(ok); got != "" {
		t.Fatalf("ok result: %q", got)
	}
	failed := &dbadmin.ExecResult{RunResult: dbadmin.RunResult{Statements: []dbadmin.StatementResult{
		{SQL: "a"}, {SQL: "b", Error: &dbadmin.PGError{Message: "boom"}}}}}
	if got := ddlError(failed); got != "boom" {
		t.Fatalf("failed result: %q", got)
	}
	if got := ddlError(&dbadmin.ExecResult{}); got == "" {
		t.Fatal("a result that is not OK must give an error")
	}
}
