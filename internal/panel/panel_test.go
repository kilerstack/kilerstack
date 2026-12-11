package panel

import (
	"strings"
	"testing"
)

func TestTemplatesParse(t *testing.T) {
	p := &Panel{}
	p.loadTemplates()
	for _, name := range []string{"projects", "home_overview", "tables", "sql", "auth_users", "auth_config", "auth_providers", "auth_emails", "auth_policies", "storage_files", "storage_settings", "storage_policies", "functions_list", "functions_new", "functions_detail", "functions_secrets", "functions_logs", "database", "extensions_page", "cron_page", "backups_page", "database_graph", "database_tables", "database_functions", "database_triggers", "database_types", "database_indexes", "database_publications", "database_roles", "database_settings", "advisors_page", "advisors_query", "realtime_inspector", "realtime_settings", "realtime_policies", "logs", "settings", "login", "error", "home_rotated", "plugins_list", "plugins_catalog", "plugins_install", "plugins_upload", "plugins_detail"} {
		if p.pages[name] == nil {
			t.Errorf("page %s missing", name)
		}
	}
}

func TestSafeNextBasic(t *testing.T) {
	for in, want := range map[string]string{"": "/", "/projects/a": "/projects/a", "//evil.com": "/", "https://evil.com": "/", "/login": "/", "/\\evil": "/"} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseEnv(t *testing.T) {
	kv, order := parseEnv("# c\nA=1\nexport B=\"two words\"\nC='x'\nbad line\nA=3\n")
	if len(order) != 3 || kv["A"] != "3" || kv["B"] != "two words" || kv["C"] != "x" {
		t.Fatalf("got %v %v", kv, order)
	}
}

func TestHelpers(t *testing.T) {
	if got := slugRef("My App 2!"); got != "myapp2" {
		t.Errorf("slugRef = %q", got)
	}
	if got := slugRef("12 apps"); got != "apps" {
		t.Errorf("slugRef digits = %q", got)
	}
	if got := normalizeList("web, ios\nweb, android"); got != "web,ios,android" {
		t.Errorf("normalizeList = %q", got)
	}
	if got := asciiJSON([]byte(`{"a":"ş"}`)); strings.ContainsRune(got, 'ş') {
		t.Errorf("asciiJSON kept non-ASCII: %s", got)
	}
	if got := humanBytes(1536); got != "1.5 KB" {
		t.Errorf("humanBytes = %q", got)
	}
	if got := thousands(1204); got != "1,204" {
		t.Errorf("thousands = %q", got)
	}
}

func TestLogLinesEscapes(t *testing.T) {
	out := string(logLines([]string{"<b>ERROR</b> x"}))
	if strings.Contains(out, "<b>") || !strings.Contains(out, "lv-err") {
		t.Errorf("bad output %q", out)
	}
}

func TestJobSteps(t *testing.T) {
	s := newJobStore()
	j := s.start("k", "r", "t", "a", "b")
	if s.start("k", "r", "t", "a") != nil {
		t.Fatal("second running job must be refused")
	}
	j.Advance(0)
	j.Finish("boom")
	v := j.Snapshot()
	if !v.Done || v.Steps[1].State != "bad" {
		t.Errorf("%+v", v)
	}
}
