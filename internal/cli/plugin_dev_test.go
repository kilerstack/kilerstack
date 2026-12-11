package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kilerstack/kilerstack/internal/plugin"
)

// plugin new makes a package that passes lint, with a ui function, its page and the SDK.
func TestPluginNewPassesLint(t *testing.T) {
	dir := t.TempDir()
	if err := runPluginNew([]string{"demo-thing", "--dir", dir}); err != nil {
		t.Fatal(err)
	}
	m, ps, err := plugin.Lint(filepath.Join(dir, "demo-thing"))
	if err != nil || ps != nil {
		t.Fatalf("lint: %v %v", err, ps)
	}
	if len(m.Functions) != 2 || !m.Functions[1].UI || m.UI.Pages[0].Function != "ui" {
		t.Fatalf("manifest %+v", m)
	}
	sdk, _ := os.ReadFile(filepath.Join(dir, "demo-thing", "functions", "ui", "ui.ts"))
	want, _ := os.ReadFile(filepath.Join("..", "..", "plugins", "sdk", "ui.ts"))
	if len(sdk) == 0 || string(sdk) != string(want) {
		t.Fatal("the SDK copy differs from plugins/sdk/ui.ts")
	}
	for _, f := range []string{"README.md", "CHANGELOG.md", "test/health.sql", "sql/001_init.sql", "functions/hello/index.ts"} {
		b, err := os.ReadFile(filepath.Join(dir, "demo-thing", f))
		if err != nil || strings.Contains(string(b), "{{") {
			t.Errorf("%s: %v or a placeholder left", f, err)
		}
	}
	if err := runPluginNew([]string{"demo-thing", "--dir", dir}); err == nil {
		t.Error("a second new over the same directory was allowed")
	}
	if err := runPluginNew([]string{"Bad_Id", "--dir", dir}); err == nil {
		t.Error("a bad id was allowed")
	}
}

func TestDevChanges(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	old := map[string]fileStamp{"a": {t0, 1}, "b": {t0, 2}, "c": {t0, 3}}
	cur := map[string]fileStamp{"a": {t0, 1}, "b": {t0.Add(time.Second), 2}, "c": {t0, 4}, "d": {t0, 1}}
	if got := devChanges(old, cur); !reflect.DeepEqual(got, []string{"b", "c", "d"}) {
		t.Fatalf("changes %v", got)
	}
	delete(cur, "a")
	if got := devChanges(old, cur); got[0] != "a" {
		t.Fatalf("removed file: %v", got)
	}
	if devChanges(old, old) != nil {
		t.Fatal("no change reported a change")
	}
	// The snapshot skips dot files and dot directories, like the package.
	dir := t.TempDir()
	for _, f := range []string{"x.sql", ".hidden", ".git/config", "functions/a/index.ts"} {
		p := filepath.Join(dir, f)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("x"), 0o644)
	}
	snap, err := devSnapshot(dir)
	if err != nil || len(snap) != 2 {
		t.Fatalf("snapshot %v %v", snap, err)
	}
}

func TestChangedMigrations(t *testing.T) {
	applied := []plugin.AppliedMigration{{File: "001.sql", Checksum: "a"}, {File: "002.sql", Checksum: "b"}, {File: "gone.sql", Checksum: "c"}}
	local := []plugin.Migration{{File: "001.sql", Checksum: "a"}, {File: "002.sql", Checksum: "B"}, {File: "003.sql", Checksum: "d"}}
	if got := changedMigrations(applied, local); !reflect.DeepEqual(got, []string{"002.sql"}) {
		t.Fatalf("%v", got)
	}
}

func TestNewLogLines(t *testing.T) {
	cases := []struct{ prev, cur, want []string }{
		{nil, []string{"a"}, []string{"a"}},
		{[]string{"a", "b"}, []string{"a", "b", "c"}, []string{"c"}},
		{[]string{"a", "b", "c"}, []string{"b", "c", "d", "e"}, []string{"d", "e"}},
		{[]string{"a", "b"}, []string{"a", "b"}, []string{}},
		{[]string{"x"}, []string{"y"}, []string{"y"}},
	}
	for _, c := range cases {
		if got := newLogLines(c.prev, c.cur); !reflect.DeepEqual(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("%v %v: got %v, want %v", c.prev, c.cur, got, c.want)
		}
	}
	logs := "x [ref/app-config-ui] hello\n[ref/app-config-uix] also\n[ref/other-ui] no\n[ref2/app-config-ui] no\n"
	if got := pluginLogLines(logs, "ref", "app-config"); len(got) != 2 {
		// "app-config-uix" is a function of app-config too (any slug); another plugin or project is not.
		t.Fatalf("%v", got)
	}
}

// Every copy of the SDK in the catalog and the e2e fixtures is the current one.
func TestSDKCopiesMatch(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", "plugins", "sdk", "ui.ts"))
	if err != nil {
		t.Fatal(err)
	}
	for _, pat := range []string{"../../plugins/*/functions/*/ui.ts", "../../e2e/fixtures/plugins/*/functions/*/ui.ts"} {
		files, _ := filepath.Glob(pat)
		for _, f := range files {
			if b, _ := os.ReadFile(f); string(b) != string(want) {
				t.Errorf("%s differs from plugins/sdk/ui.ts: copy it again", f)
			}
		}
	}
	// revenuecat-sync and fcm-push share code with their ui function the same way.
	for _, pair := range [][2]string{{"revenuecat-sync/functions/refresh/sync.ts", "revenuecat-sync/functions/ui/sync.ts"},
		{"fcm-push/functions/send/push.ts", "fcm-push/functions/ui/push.ts"}, {"fcm-push/functions/send/push.ts", "fcm-push/functions/deliver/push.ts"},
		{"llm-proxy/functions/chat/provider.ts", "llm-proxy/functions/ui/provider.ts"}} {
		a, _ := os.ReadFile("../../plugins/" + pair[0])
		b, _ := os.ReadFile("../../plugins/" + pair[1])
		if len(a) == 0 || string(a) != string(b) {
			t.Errorf("plugins/%s and plugins/%s differ: copy the first to the second", pair[0], pair[1])
		}
	}
}
