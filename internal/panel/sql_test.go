package panel

import (
	"strings"
	"testing"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

func sp(s string) *string { return &s }

func TestFirstLineAndDeriveName(t *testing.T) {
	cases := map[string]string{
		"-- all users\nselect 1": "All users",
		"\n\n  select * from t":  "Select * from t",
		"/* note */\nselect 1":   "Note",
		"":                       "Untitled query",
		"   \n -- \n":            "Untitled query",
		strings.Repeat("x", 100): "X" + strings.Repeat("x", 59) + "...",
	}
	for in, want := range cases {
		if got := deriveName(in); got != want {
			t.Errorf("deriveName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLimitFromForm(t *testing.T) {
	cases := map[string]int{"": 0, "none": dbadmin.NoLimit, "0": dbadmin.NoLimit, "100": 100, "1000": 1000, "-5": 0, "abc": 0}
	for in, want := range cases {
		if got := limitFromForm(in); got != want {
			t.Errorf("limitFromForm(%q) = %d, want %d", in, got, want)
		}
	}
	if limitLabel(100) != "limit 100 rows" || limitLabel(dbadmin.MaxExecRows) != "no row limit" {
		t.Errorf("labels: %q %q", limitLabel(100), limitLabel(dbadmin.MaxExecRows))
	}
}

func TestFmtDur(t *testing.T) {
	cases := map[float64]string{0.2: "<1s", 3.9: "3s", 65: "1m 5s", 3700: "1h 1m"}
	for in, want := range cases {
		if got := fmtDur(in); got != want {
			t.Errorf("fmtDur(%v) = %q, want %q", in, got, want)
		}
	}
}

func testResult() dbadmin.StatementResult {
	return dbadmin.StatementResult{
		HasRows: true,
		Columns: []dbadmin.Column{{Name: "i", Type: "int4"}, {Name: "big", Type: "int8"}, {Name: "b", Type: "bool"}, {Name: "j", Type: "jsonb"}, {Name: "t", Type: "text"}},
		Rows: [][]*string{
			{sp("1"), sp("12345678901234567890"), sp("t"), sp(`{"a":[1]}`), sp("a|b\nc")},
			{nil, sp("5"), sp("f"), sp("not json"), nil},
		},
	}
}

func TestResultJSON(t *testing.T) {
	got := string(resultJSON(testResult()))
	for _, want := range []string{`"i": 1`, `"big": "12345678901234567890"`, `"b": true`, `"j": {"a":[1]}`, `"t": "a|b\nc"`, `"i": null`, `"b": false`, `"j": "not json"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in\n%s", want, got)
		}
	}
	if empty := string(resultJSON(dbadmin.StatementResult{HasRows: true})); strings.TrimSpace(empty) != "[]" {
		t.Errorf("empty result: %q", empty)
	}
}

func TestResultMarkdownAndCSV(t *testing.T) {
	md := resultMarkdown(testResult())
	for _, want := range []string{"| i | big | b | j | t |", "| --- | --- | --- | --- | --- |", `a\|b<br>c`, "| NULL |"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown misses %q:\n%s", want, md)
		}
	}
	csv := string(resultCSV(testResult()))
	if !strings.HasPrefix(csv, "i,big,b,j,t\n1,12345678901234567890,t,") || !strings.Contains(csv, "\"a|b\nc\"") {
		t.Errorf("csv:\n%s", csv)
	}
}

func TestSamples(t *testing.T) {
	if len(sqlTemplates) < 10 {
		t.Errorf("want 10+ templates, have %d", len(sqlTemplates))
	}
	seen := map[string]bool{}
	for _, list := range [][]sqlSample{sqlTemplates, sqlExamples} {
		for _, s := range list {
			if s.Slug == "" || s.Title == "" || strings.TrimSpace(s.SQL) == "" {
				t.Errorf("incomplete sample %+v", s)
			}
			if strings.ContainsAny(s.Slug, " /?&") {
				t.Errorf("slug %q is not URL safe", s.Slug)
			}
		}
	}
	for _, s := range sqlTemplates {
		if seen[s.Slug] {
			t.Errorf("duplicate template slug %s", s.Slug)
		}
		seen[s.Slug] = true
	}
	if findSample(sqlTemplates, "create-table") == nil || findSample(sqlTemplates, "nope") != nil {
		t.Error("findSample")
	}
}
