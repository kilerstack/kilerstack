package panel

import (
	"net/url"
	"strings"
	"testing"
)

func TestMatchScore(t *testing.T) {
	q := func(s string) url.Values { v, _ := url.ParseQuery(s); return v }
	if matchScore("/projects/a/auth/users", "/projects/a/auth/settings", nil) != 0 {
		t.Error("other page matched")
	}
	if matchScore("/projects/a/functions", "/projects/a/functions/secrets", nil) == 0 {
		t.Error("prefix should match")
	}
	if matchScore("/projects/a/functions/secrets", "/projects/a/functions/secrets", nil) <= matchScore("/projects/a/functions", "/projects/a/functions/secrets", nil) {
		t.Error("longer path must win")
	}
	if matchScore("/projects/a/logs?service=rest", "/projects/a/logs", q("service=auth")) != 0 {
		t.Error("query mismatch matched")
	}
	if matchScore("/projects/a/logs?service=rest", "/projects/a/logs", q("service=rest")) == 0 {
		t.Error("query match missed")
	}
}

func TestModulesRegistered(t *testing.T) {
	want := []string{"home", "tables", "sql", "database", "auth", "storage", "functions", "realtime", "plugins", "advisors", "logs", "settings"}
	mods := sortedModules()
	if len(mods) != len(want) {
		t.Fatalf("got %d modules, want %d", len(mods), len(want))
	}
	for i, m := range mods {
		if m.ID != want[i] {
			t.Errorf("rail position %d: %s, want %s", i, m.ID, want[i])
		}
		if m.Icon == "" || !strings.Contains(string(icon(m.Icon)), "<path") && !strings.Contains(string(icon(m.Icon)), "<rect") && !strings.Contains(string(icon(m.Icon)), "<circle") {
			t.Errorf("module %s has no icon", m.ID)
		}
	}
}

func TestURLHelpers(t *testing.T) {
	if got := urlSet("/p/x?schema=public", "sheet", "connect"); got != "/p/x?schema=public&sheet=connect" {
		t.Errorf("urlSet = %q", got)
	}
	if got := urlClose("/p/x?schema=public&sheet=connect&new=1"); got != "/p/x?schema=public" {
		t.Errorf("urlClose = %q", got)
	}
}

func TestEnvKind(t *testing.T) {
	t.Setenv("KILERSTACK_ENV", "production")
	if (&Panel{}).envKind() != "production" {
		t.Error("env override")
	}
	t.Setenv("KILERSTACK_ENV", "")
	if (&Panel{}).envKind() != "local" {
		t.Error("default is local")
	}
}
