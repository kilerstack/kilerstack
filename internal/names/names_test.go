package names

import (
	"strings"
	"testing"
)

func TestDefaultNames(t *testing.T) {
	s, err := For("")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"Product": "kilerstack", "EnvPrefix": "KILERSTACK_", "ResourcePrefix": "ks",
		"MetaDB": "kilerstack", "TemplateDB": "kilerstack_template", "RealtimeMetaDB": "kilerstack_realtime",
		"MigrationsTable": "kilerstack_migrations", "RequestLogTable": "_kilerstack_request_log",
		"RealtimeTenantSuffix": "realtime.kilerstack.internal", "RealtimeSecretLabel": "kilerstack/realtime/",
		"RealtimeIssuer": "kilerstack", "NetChannel": "kilerstack_net", "CronChannel": "kilerstack_cron",
		"CronLock": "kilerstack_cron", "LabelPrefix": "kilerstack.", "SessionCookie": "kilerstack_session",
		"AppName": "kilerstack", "StorageAppName": "kilerstack-storage", "CronAppName": "kilerstack_cron",
	}
	check(t, s, want)
}

func TestLegacyNames(t *testing.T) {
	for _, v := range []string{"growbase", " Growbase ", "GROWBASE"} {
		s, err := For(v)
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		want := map[string]string{
			"Product": "growbase", "EnvPrefix": "GROWBASE_", "ResourcePrefix": "gb",
			"MetaDB": "growbase", "TemplateDB": "growbase_template", "RealtimeMetaDB": "growbase_realtime",
			"MigrationsTable": "growbase_migrations", "RequestLogTable": "_growbase_request_log",
			"RealtimeTenantSuffix": "realtime.growbase.internal", "RealtimeSecretLabel": "growbase/realtime/",
			"RealtimeIssuer": "growbase", "NetChannel": "growbase_net", "CronChannel": "growbase_cron",
			"CronLock": "growbase_cron", "LabelPrefix": "growbase.", "SessionCookie": "growbase_session",
			"AppName": "growbase", "StorageAppName": "growbase-storage", "CronAppName": "growbase_cron",
		}
		check(t, s, want)
	}
}

func check(t *testing.T, s *Set, want map[string]string) {
	t.Helper()
	got := map[string]string{
		"Product": s.Product, "EnvPrefix": s.EnvPrefix, "ResourcePrefix": s.ResourcePrefix,
		"MetaDB": s.MetaDB, "TemplateDB": s.TemplateDB, "RealtimeMetaDB": s.RealtimeMetaDB,
		"MigrationsTable": s.MigrationsTable, "RequestLogTable": s.RequestLogTable,
		"RealtimeTenantSuffix": s.RealtimeTenantSuffix, "RealtimeSecretLabel": s.RealtimeSecretLabel,
		"RealtimeIssuer": s.RealtimeIssuer, "NetChannel": s.NetChannel, "CronChannel": s.CronChannel,
		"CronLock": s.CronLock, "LabelPrefix": s.LabelPrefix, "SessionCookie": s.SessionCookie,
		"AppName": s.AppName, "StorageAppName": s.StorageAppName, "CronAppName": s.CronAppName,
	}
	if len(got) != len(want) {
		t.Fatalf("test covers %d names, want %d", len(got), len(want))
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %q, want %q", k, got[k], w)
		}
	}
}

func TestUnknownSwitchIsAnError(t *testing.T) {
	for _, v := range []string{"kilerstack", "gb", "growbse", "1"} {
		if _, err := For(v); err == nil {
			t.Errorf("For(%q): want error", v)
		}
	}
}

func TestResourceAndLabel(t *testing.T) {
	d, _ := For("")
	l, _ := For("growbase")
	if got := d.Resource("prod", "db"); got != "ks-prod-db" {
		t.Errorf("default Resource = %q", got)
	}
	if got := l.Resource("prod", "abc", "auth"); got != "gb-prod-abc-auth" {
		t.Errorf("legacy Resource = %q", got)
	}
	if got := d.Resource("mig"); got != "ks-mig" {
		t.Errorf("Resource without parts = %q", got)
	}
	if d.Label("instance") != "kilerstack.instance" || l.Label("cfg") != "growbase.cfg" {
		t.Errorf("labels: %q %q", d.Label("instance"), l.Label("cfg"))
	}
}

func TestRewrite(t *testing.T) {
	in := "create table net._kilerstack_request_log(id int); select pg_notify('kilerstack_net', ''); -- $KILERSTACK_DATA_DIR, Kilerstack"
	d, _ := For("")
	l, _ := For("growbase")
	if d.Rewrite(in) != in {
		t.Error("default names must not change text")
	}
	want := "create table net._growbase_request_log(id int); select pg_notify('growbase_net', ''); -- $GROWBASE_DATA_DIR, Growbase"
	if got := l.Rewrite(in); got != want {
		t.Errorf("legacy text = %q", got)
	}
	if strings.Contains(l.Rewrite(in), "kilerstack") {
		t.Error("legacy text still names kilerstack")
	}
}

func TestEnvFallback(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	if v, ok := lookupEnv(get, "KILERSTACK_INSTANCE"); ok || v != "" {
		t.Errorf("unset: %q %v", v, ok)
	}
	env["GROWBASE_INSTANCE"] = "prod"
	if v, ok := lookupEnv(get, "KILERSTACK_INSTANCE"); !ok || v != "prod" {
		t.Errorf("fallback: %q %v", v, ok)
	}
	env["KILERSTACK_INSTANCE"] = "dev"
	if v, _ := lookupEnv(get, "KILERSTACK_INSTANCE"); v != "dev" {
		t.Errorf("KILERSTACK_* wins: %q", v)
	}
	env["KILERSTACK_INSTANCE"] = ""
	if v, _ := lookupEnv(get, "KILERSTACK_INSTANCE"); v != "prod" {
		t.Errorf("empty KILERSTACK_* falls back: %q", v)
	}
	// A key without the prefix has no fallback.
	env["GROWBASE_X"] = "1"
	if v, ok := lookupEnv(get, "OTHER_X"); ok || v != "" {
		t.Errorf("non-prefixed key: %q %v", v, ok)
	}
	if v, _ := lookupEnv(get, "KILERSTACK_LEGACY_NAMES"); v != "" {
		t.Errorf("switch must not come from GROWBASE_: %q", v)
	}
}

// Real environment: Getenv reads t.Setenv values.
func TestGetenvReadsProcessEnv(t *testing.T) {
	t.Setenv("KILERSTACK_NAMES_TEST", "")
	t.Setenv("GROWBASE_NAMES_TEST", "old")
	if got := Getenv("KILERSTACK_NAMES_TEST"); got != "old" {
		t.Errorf("got %q", got)
	}
	t.Setenv("KILERSTACK_NAMES_TEST", "new")
	if got := Getenv("KILERSTACK_NAMES_TEST"); got != "new" {
		t.Errorf("got %q", got)
	}
}
