package plugin

import (
	"strings"
	"testing"
)

const goodManifest = `schema: 1
id: fcm-push
name: Firebase Push
version: 1.0.0
summary: Send push notifications.
kilerstack: ">=0.3.0 <2.0.0"
requires: [{id: jobs, version: ">=1.0.0"}]
permissions:
  - read:auth.users(id,email)
  - write:public.profiles(push_token)
  - net:fcm.googleapis.com
  - net:10.0.0.5:8080
  - cron
settings:
  - { key: default_ttl, label: Default TTL, type: number, default: 3600, min: 0, max: 86400 }
  - { key: topic_prefix, label: Topic prefix, type: text }
  - { key: enabled, label: Enabled, type: boolean, default: true }
  - { key: mode, label: Mode, type: select, options: [fast, slow], default: fast }
  - { key: extra, label: Extra, type: json, default: {a: 1, b: [1, 2]} }
  - { key: site, label: Site, type: url, default: "https://example.com" }
secrets:
  - { key: FIREBASE_SERVICE_ACCOUNT, label: Service account JSON, type: json, required: true }
functions:
  - { slug: send, verify_jwt: true }
  - { slug: ui, verify_jwt: false, ui: true }
cron:
  - { name: prune-tokens, schedule: "0 4 * * *", sql: "select plugin_fcm_push.prune_tokens()" }
triggers:
  - { table: public.profiles, events: [delete], run: plugin_fcm_push.on_profile_delete }
exports:
  - plugin_fcm_push.has_device(uuid)
ui:
  pages:
    - { id: overview, title: Push, function: ui }
    - id: stats
      title: Stats
      blocks:
        - { type: stats, items: [{ label: Devices, sql: "select count(*) from plugin_fcm_push.tokens" }] }
        - { type: table, source: plugin_fcm_push.log, columns: [sent_at, title], page_size: 20 }
health: test/health.sql
`

func parseValid(t *testing.T, src string) *Manifest {
	t.Helper()
	m, ps := ParseManifest([]byte(src))
	if ps != nil {
		t.Fatalf("parse: %v", ps)
	}
	if ps := m.Validate(); ps != nil {
		t.Fatalf("validate: %v", ps)
	}
	return m
}

func TestManifestGood(t *testing.T) {
	m := parseValid(t, goodManifest)
	if m.ID != "fcm-push" || len(m.Perms()) != 5 || !m.hasPerm(PermCron) {
		t.Fatalf("manifest: %+v", m)
	}
	if got := strings.Join(m.NetHosts(), ","); got != "fcm.googleapis.com,10.0.0.5:8080" {
		t.Fatalf("net hosts %q", got)
	}
	if m.Settings[0].Default != float64(3600) || m.Settings[2].Default != true {
		t.Fatalf("defaults %#v %#v", m.Settings[0].Default, m.Settings[2].Default)
	}
	if !m.Functions[0].JWT() || m.Functions[1].JWT() {
		t.Fatal("verify_jwt")
	}
}

// Every validation error class names the file and the key.
func TestManifestErrors(t *testing.T) {
	replace := func(old, new string) string {
		if !strings.Contains(goodManifest, old) {
			t.Fatalf("fixture has no %q", old)
		}
		return strings.Replace(goodManifest, old, new, 1)
	}
	cases := []struct {
		name, src, key, msg string
	}{
		{"unknown top key", goodManifest + "expose: [x]\n", "expose", "unknown key"},
		{"unknown nested key", replace("{ slug: send, verify_jwt: true }", "{ slug: send, verfy_jwt: true }"), "functions[0].verfy_jwt", "unknown key"},
		{"unknown block key", replace("page_size: 20", "page_size: 20, sort: x"), "ui.pages[1].blocks[1].sort", "unknown key"},
		{"schema", replace("schema: 1", "schema: 2"), "schema", "must be 1"},
		{"id", replace("id: fcm-push", "id: Fcm_Push"), "id", "not a plugin id"},
		{"id double dash", replace("id: fcm-push", "id: fcm--push"), "id", "not a plugin id"},
		{"id too long", replace("id: fcm-push", "id: abcdefghijklmnopqrstuvwxy"), "id", "not a plugin id"},
		{"version", replace("version: 1.0.0", "version: 1.0"), "version", "not a semantic version"},
		{"range", replace(`kilerstack: ">=0.3.0 <2.0.0"`, `kilerstack: "newest"`), "kilerstack", "not a version range"},
		{"requires self", replace("{id: jobs,", "{id: fcm-push,"), "requires[0].id", "itself"},
		{"permission kind", replace("- cron\n", "- storage:x\n"), "permissions[4]", "unknown permission"},
		{"permission system schema", replace("read:auth.users(id,email)", "read:storage.objects"), "permissions[0]", "system schema"},
		{"permission other plugin", replace("read:auth.users(id,email)", "read:plugin_jobs.queue"), "permissions[0]", "belongs to a plugin"},
		{"permission pg_catalog", replace("read:auth.users(id,email)", "read:pg_catalog.pg_authid"), "permissions[0]", "system schema"},
		{"permission columns", replace("read:auth.users(id,email)", "read:auth.users(id,Email)"), "permissions[0]", "not a column name"},
		{"permission dup column", replace("read:auth.users(id,email)", "read:auth.users(id,id)"), "permissions[0]", "twice"},
		{"permission no table", replace("read:auth.users(id,email)", "read:users"), "permissions[0]", "<schema>.<table>"},
		{"net wildcard", replace("net:fcm.googleapis.com", "net:*.googleapis.com"), "permissions[2]", "wildcards"},
		{"net bad host", replace("net:fcm.googleapis.com", "net:bad host"), "permissions[2]", "net:bad host"},
		{"duplicate permission", replace("- cron\n", "- cron\n  - cron\n"), "permissions[5]", "twice"},
		{"setting type", replace("type: text }", "type: string }"), "settings[1].type", "not a type"},
		{"setting key", replace("key: topic_prefix", "key: TopicPrefix"), "settings[1].key", "[a-z]"},
		{"setting default", replace("default: 3600", "default: big"), "settings[0].default", "not a number"},
		{"setting min", replace("default: 3600", "default: -1"), "settings[0].default", "below the minimum"},
		{"select options", replace("options: [fast, slow]", "options: []"), "settings[3].options", "needs a list"},
		{"select default", replace("default: fast", "default: medium"), "settings[3].default", "one of"},
		{"url default", replace(`default: "https://example.com"`, `default: "ftp://x"`), "settings[5].default", "not an http"},
		{"options on text", replace("type: text }", "type: text, options: [a] }"), "settings[1].options", "only a select"},
		{"secret key", replace("key: FIREBASE_SERVICE_ACCOUNT", "key: firebase"), "secrets[0].key", "[A-Z]"},
		{"secret setting prefix", replace("key: FIREBASE_SERVICE_ACCOUNT", "key: SETTING_X"), "secrets[0].key", "SETTING_"},
		{"secret default", replace("type: json, required: true", "type: json, default: x"), "secrets[0].default", "no default"},
		{"function slug", replace("slug: send", "slug: Send"), "functions[0].slug", "not a function slug"},
		{"cron without permission", replace("  - cron\n", ""), "cron", `"cron" permission`},
		{"cron schedule", replace(`"0 4 * * *"`, `"0 4 * *"`), "cron[0].schedule", "invalid schedule"},
		{"cron name", replace("name: prune-tokens", "name: Prune"), "cron[0].name", "must match"},
		{"cron sql and function", replace(`sql: "select plugin_fcm_push.prune_tokens()" }`, `sql: "select 1", function: send }`), "cron[0]", "one of them"},
		{"cron unknown function", replace(`sql: "select plugin_fcm_push.prune_tokens()" }`, `function: nope }`), "cron[0].function", "not a function"},
		{"cron ui function", replace(`sql: "select plugin_fcm_push.prune_tokens()" }`, `function: ui }`), "cron[0].function", "ui function"},
		{"cron no sql", replace(`, sql: "select plugin_fcm_push.prune_tokens()" }`, ` }`), "cron[0].sql", "is required"},
		{"requires optional key", replace(`version: ">=1.0.0"}]`, `version: ">=1.0.0", optonal: true}]`), "requires[0].optonal", "unknown key"},
		{"trigger event", replace("events: [delete]", "events: [truncate]"), "triggers[0].events[0]", "insert, update, delete"},
		{"trigger schema", replace("table: public.profiles,", "table: storage.objects,"), "triggers[0].table", "system schema"},
		{"trigger function", replace("run: plugin_fcm_push.on_profile_delete", "run: public.on_profile_delete"), "triggers[0].run", "plugin schema"},
		{"ui page function", replace("function: ui }", "function: nope }"), "ui.pages[0].function", "not in functions"},
		{"ui block type", replace("type: stats,", "type: chart,"), "ui.pages[1].blocks[0].type", "not a block type"},
		{"export other schema", replace("plugin_fcm_push.has_device(uuid)", "public.has_device(uuid)"), "exports[0]", "plugin schema"},
		{"export no parens", replace("plugin_fcm_push.has_device(uuid)", "plugin_fcm_push.has_device"), "exports[0]", "<schema>.<function>"},
		{"export quoted", replace("plugin_fcm_push.has_device(uuid)", `'plugin_fcm_push."Has"(uuid)'`), "exports[0]", "<schema>.<function>"},
		{"export arg name", replace("plugin_fcm_push.has_device(uuid)", `"plugin_fcm_push.has_device(uuid, text = 'x')"`), "exports[0]", "not a type name"},
		{"export twice", replace("  - plugin_fcm_push.has_device(uuid)\n", "  - plugin_fcm_push.has_device(uuid)\n  - plugin_fcm_push.has_device( uuid )\n"), "exports[1]", "twice"},
		{"export shape", replace("  - plugin_fcm_push.has_device(uuid)\n", "  - {fn: x}\n"), "", "cannot unmarshal"},
		{"health path", replace("health: test/health.sql", "health: ../health.sql"), "health", "relative path"},
		{"bad yaml", "schema: [1\n", "", "not valid YAML"},
		{"wrong shape", replace(`requires: [{id: jobs, version: ">=1.0.0"}]`, "requires: x"), "requires", "must be a list"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, ps := ParseManifest([]byte(c.src))
			if ps == nil {
				ps = m.Validate()
			}
			for _, p := range ps {
				if p.File == ManifestFile && p.Key == c.key && strings.Contains(p.Msg, c.msg) {
					return
				}
			}
			t.Fatalf("want %s: %q containing %q, got:\n%v", ManifestFile, c.key, c.msg, ps)
		})
	}
}

func TestPermissionParse(t *testing.T) {
	p, err := ParsePermission("read:auth.users( email , id )")
	if err != nil || p.String() != "read:auth.users(email,id)" || p.QualifiedTable() != "auth.users" {
		t.Fatalf("%v %v", p, err)
	}
	if p, _ := ParsePermission("net:API.Example.com:443"); p.Host != "api.example.com:443" {
		t.Fatalf("host %q", p.Host)
	}
	for _, bad := range []string{"cron:x", "net:", "read:", "write:public.t(a", "read:public", "exec:x", ""} {
		if _, err := ParsePermission(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestExports(t *testing.T) {
	for in, want := range map[string]string{
		"plugin_x.f()":                                   "plugin_x.f()",
		"plugin_x.is_premium(uuid,text)":                 "plugin_x.is_premium(uuid, text)",
		" plugin_x.g( timestamp  with time zone, int[])": "plugin_x.g(timestamp with time zone, int[])",
		"plugin_x.h(public.my_type)":                     "plugin_x.h(public.my_type)",
	} {
		got, err := NormalizeExport("plugin_x", in)
		if err != nil || got != want {
			t.Errorf("%q: got %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"plugin_y.f()", "plugin_x.f", "plugin_x.f(uuid", "plugin_x.f(uuid) x", "plugin_x.f(a b c d; drop)",
		"plugin_x.F()", "plugin_x.f(uuid,)", "plugin_x.f(text) returns int"} {
		if _, err := NormalizeExport("plugin_x", bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	m := parseValid(t, goodManifest)
	if len(m.Exports) != 1 || m.Exports[0] != "plugin_fcm_push.has_device(uuid)" {
		t.Fatalf("exports %v", m.Exports)
	}
	if r := newResult(m, nil); len(r.Exports) != 1 {
		t.Fatalf("result exports %v", r.Exports)
	}
}

func TestPermissionIncrease(t *testing.T) {
	old := parseValid(t, goodManifest)
	same := parseValid(t, goodManifest)
	if inc := PermissionIncrease(old, same); len(inc) != 0 {
		t.Fatalf("same manifest: %v", inc)
	}
	more := parseValid(t, strings.NewReplacer(
		"read:auth.users(id,email)", "read:auth.users(id,email,phone)",
		"- cron\n", "- cron\n  - net:api.example.com\n  - read:public.orders\n",
		"events: [delete]", "events: [delete, update]",
		"  - plugin_fcm_push.has_device(uuid)\n", "  - plugin_fcm_push.has_device(uuid)\n  - plugin_fcm_push.count_devices()\n",
		`requires: [{id: jobs, version: ">=1.0.0"}]`, `requires: [{id: jobs, version: ">=1.0.0"}, {id: audit-log, optional: true}]`,
	).Replace(goodManifest))
	got := strings.Join(PermissionIncrease(old, more), " ")
	for _, want := range []string{"read:auth.users(email,id,phone)", "net:api.example.com", "read:public.orders", "trigger:public.profiles(delete,update)",
		"export:plugin_fcm_push.count_devices()", "uses:audit-log"} {
		if !strings.Contains(got, want) {
			t.Errorf("increase %q misses %q", got, want)
		}
	}
	if strings.Contains(got, "has_device") || strings.Contains(got, "uses:jobs") {
		t.Errorf("an export the old version had is not new: %q", got)
	}
	// Fewer columns or a narrower list is not an increase.
	less := parseValid(t, strings.Replace(goodManifest, "read:auth.users(id,email)", "read:auth.users(id)", 1))
	if inc := PermissionIncrease(old, less); len(inc) != 0 {
		t.Fatalf("narrower: %v", inc)
	}
	// A column list after the whole table is covered by the old grant.
	whole := parseValid(t, strings.Replace(goodManifest, "read:auth.users(id,email)", "read:auth.users", 1))
	if inc := PermissionIncrease(whole, old); len(inc) != 0 {
		t.Fatalf("whole table covers columns: %v", inc)
	}
	if inc := PermissionIncrease(old, whole); len(inc) != 1 {
		t.Fatalf("columns do not cover the whole table: %v", inc)
	}
}

func TestNames(t *testing.T) {
	db := "p_" + strings.Repeat("a", 30)
	id := "abcdefghijklmnopqrstuvwx" // 24
	if !ValidID(id) {
		t.Fatal("24 chars is a valid id")
	}
	if n := LoginName(db, id); len(n) > 63 {
		t.Fatalf("login %q is %d chars", n, len(n))
	}
	if got := LoginName("p_abcd", "fcm-push"); got != "p_abcd_pl_fcm_push" {
		t.Fatal(got)
	}
	if SchemaName("fcm-push") != "plugin_fcm_push" || FunctionName("fcm-push", "send") != "fcm-push-send" ||
		CronName("fcm-push", "x") != "plugin:fcm-push:x" || TriggerName("fcm-push", 2) != "plugin_fcm_push__2" {
		t.Fatal("names")
	}
	if SecretEnv("fcm-push", "KEY") != "PLUGIN_FCM_PUSH_KEY" || SettingEnv("fcm-push", "ttl") != "PLUGIN_FCM_PUSH_SETTING_TTL" {
		t.Fatal("env names")
	}
	for _, bad := range []string{"a", "1ab", "ab-", "-ab", "a--b", "a_b", "AB"} {
		if ValidID(bad) {
			t.Errorf("%q is valid", bad)
		}
	}
}

func TestSettingsValues(t *testing.T) {
	m := parseValid(t, goodManifest)
	num, _ := field(m.Settings, "default_ttl")
	if v, err := ValidateValue(num, "120"); err != nil || v != float64(120) || ValueText(v) != "120" {
		t.Fatalf("%v %v", v, err)
	}
	if _, err := ValidateValue(num, 1e9); err == nil {
		t.Fatal("max")
	}
	b, _ := field(m.Settings, "enabled")
	if v, err := ValidateValue(b, "false"); err != nil || v != false || ValueText(v) != "false" {
		t.Fatalf("%v %v", v, err)
	}
	j, _ := field(m.Settings, "extra")
	v, err := ValidateValue(j, `{"x":[1,"a"]}`)
	if err != nil || ValueText(v) != `{"x":[1,"a"]}` {
		t.Fatalf("%v %v", v, err)
	}
	if _, err := ValidateValue(j, "{bad"); err == nil {
		t.Fatal("bad json")
	}
	txt, _ := field(m.Settings, "topic_prefix")
	if _, err := ValidateValue(txt, strings.Repeat("x", maxTextValue+1)); err == nil {
		t.Fatal("long text")
	}
	eff := EffectiveSettings(m, map[string]any{"default_ttl": float64(5), "gone": "x"})
	if eff["default_ttl"] != float64(5) || eff["mode"] != "fast" || eff["gone"] != nil || ValueText(eff["extra"]) != `{"a":1,"b":[1,2]}` {
		t.Fatalf("effective %v", eff)
	}
	if _, ok := eff["topic_prefix"]; ok {
		t.Fatal("no value, no default: absent")
	}
}

func TestSemver(t *testing.T) {
	r, err := ParseRange(">=0.3.0 <1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	for v, want := range map[string]bool{"0.3.0": true, "0.9.9": true, "1.0.0": false, "0.2.9": false, "1.0.0-rc.1": true} {
		if r.Match(mustVersion(t, v)) != want {
			t.Errorf("%s in %s: want %v", v, r, want)
		}
	}
	caret, _ := ParseRange("^1.2.0")
	if !caret.Match(mustVersion(t, "1.9.0")) || caret.Match(mustVersion(t, "2.0.0")) || caret.Match(mustVersion(t, "1.1.0")) {
		t.Error("caret")
	}
	if mustVersion(t, "1.0.0-alpha").Compare(mustVersion(t, "1.0.0-alpha.1")) >= 0 ||
		mustVersion(t, "1.0.0-beta.2").Compare(mustVersion(t, "1.0.0-beta.11")) >= 0 {
		t.Error("pre-release order")
	}
	for _, bad := range []string{"1", "v1.0.0", "01.0.0", "1.0.0.0"} {
		if _, err := ParseVersion(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func mustVersion(t *testing.T, s string) Version {
	t.Helper()
	v, err := ParseVersion(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A cron job may call a function of the plugin; that function is owner-only.
func TestCronFunction(t *testing.T) {
	m := parseValid(t, strings.Replace(goodManifest, `sql: "select plugin_fcm_push.prune_tokens()" }`, `function: send }`, 1))
	if got := CronCommand(m.ID, m.Cron[0]); got != "plugin function fcm-push-send" {
		t.Fatalf("command %q", got)
	}
	if !m.cronCalls("send") || m.cronCalls("ui") {
		t.Fatal("cronCalls")
	}
	if got := CronCommand(m.ID, CronJob{SQL: "select 1"}); got != "select 1" {
		t.Fatalf("sql command %q", got)
	}
	if strings.Join(m.uses(), ",") != "uses:jobs" {
		t.Fatalf("uses %v", m.uses())
	}
	// jobCall takes only a plugin login calling a function of its own plugin.
	db := "p_abc"
	login := LoginName(db, "fcm-push")
	if jobCall(db, login, "plugin:fcm-push:x", "plugin function fcm-push-send") == nil {
		t.Fatal("own function: not a call")
	}
	for _, c := range [][2]string{
		{"postgres", "plugin function fcm-push-send"},
		{login, "select 1"},
		{login, "plugin function jobs-worker"},
		{LoginName(db, "jobs"), "plugin function fcm-push-send"},
		{LoginName("p_other", "fcm-push"), "plugin function fcm-push-send"},
	} {
		if jobCall(db, c[0], "plugin:fcm-push:x", c[1]) != nil {
			t.Errorf("%s %q: must not be a function call", c[0], c[1])
		}
	}
}
