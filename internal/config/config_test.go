package config

import "testing"

func TestProjectURL(t *testing.T) {
	c := &Config{Listen: "127.0.0.1:30000", URLScheme: "https"}
	if got := c.ProjectURL("abc"); got != "http://127.0.0.1:30000/p/abc" {
		t.Fatal(got)
	}
	c.BaseDomain = "base.example.com"
	if got := c.ProjectURL("abc"); got != "https://abc.base.example.com" {
		t.Fatal(got)
	}
}

func TestParseRange(t *testing.T) {
	if a, b, err := parseRange("30000-30999"); err != nil || a != 30000 || b != 30999 {
		t.Fatal(a, b, err)
	}
	for _, bad := range []string{"", "5-9", "30000", "30999-30000", "x-y"} {
		if _, _, err := parseRange(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestInternalURL(t *testing.T) {
	c := &Config{Listen: "127.0.0.1:30000", InternalURL: "http://x:1"}
	if c.InternalBaseURL("172.18.0.1") != "http://x:1" {
		t.Fatal("env override ignored")
	}
}

func TestPostgresImageSwitch(t *testing.T) {
	t.Setenv("KILERSTACK_INSTANCE", "tst")
	t.Setenv("KILERSTACK_DATA_DIR", t.TempDir())
	t.Setenv("KILERSTACK_POSTGRES_IMAGE", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.PostgresImage != ImagePostgres {
		t.Fatalf("default image = %q, want the pinned Supabase image %q", c.PostgresImage, ImagePostgres)
	}
	t.Setenv("KILERSTACK_POSTGRES_IMAGE", "  ghcr.io/kilerstack/postgres:17.12-ks1 ")
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.PostgresImage != "ghcr.io/kilerstack/postgres:17.12-ks1" {
		t.Fatalf("env image = %q", c.PostgresImage)
	}
}

func TestAuthModeEnv(t *testing.T) {
	t.Setenv("KILERSTACK_DATA_DIR", t.TempDir())
	t.Setenv("KILERSTACK_AUTH", "")
	c, err := Load()
	if err != nil || c.AuthMode != "container" {
		t.Fatalf("default: %v %v", c, err)
	}
	t.Setenv("KILERSTACK_AUTH", "Builtin")
	if c, err = Load(); err != nil || c.AuthMode != "builtin" {
		t.Fatalf("builtin: %v %v", c, err)
	}
	t.Setenv("KILERSTACK_AUTH", "both")
	if _, err = Load(); err == nil {
		t.Fatal("an unknown mode must fail")
	}
}

func TestLoopbackDSN(t *testing.T) {
	c := &Config{PortStart: 9000, DBPassword: "p@ss/word"}
	got := c.LoopbackDSN("supabase_auth_admin", "p_abc")
	want := "postgres://supabase_auth_admin:p%40ss%2Fword@127.0.0.1:9001/p_abc?sslmode=disable"
	if got != want {
		t.Fatalf("got %s", got)
	}
}

func TestRealtimeMode(t *testing.T) {
	t.Setenv("KILERSTACK_DATA_DIR", t.TempDir())
	for in, want := range map[string]string{"": "container", "container": "container", "builtin": "builtin", "BUILTIN": "builtin"} {
		t.Setenv("KILERSTACK_REALTIME", in)
		c, err := Load()
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if c.Realtime != want || c.RealtimeBuiltin() != (want == "builtin") {
			t.Errorf("%q: Realtime=%q builtin=%v", in, c.Realtime, c.RealtimeBuiltin())
		}
	}
	t.Setenv("KILERSTACK_REALTIME", "elixir")
	if _, err := Load(); err == nil {
		t.Error("an unknown mode must be refused")
	}
}

func TestSMTPDefaults(t *testing.T) {
	for _, k := range []string{"HOST", "PORT", "USER", "PASS", "ADMIN_EMAIL", "SENDER_NAME"} {
		t.Setenv("KILERSTACK_SMTP_"+k, "")
	}
	if SMTPDefaults() != nil {
		t.Fatal("nothing set: no default")
	}
	t.Setenv("KILERSTACK_SMTP_HOST", "smtp.example.com")
	if SMTPDefaults() != nil {
		t.Fatal("a host with no sender address must not turn the default on")
	}
	t.Setenv("KILERSTACK_SMTP_ADMIN_EMAIL", "noreply@example.com")
	t.Setenv("KILERSTACK_SMTP_PASS", "secret")
	m := SMTPDefaults()
	if m["GOTRUE_SMTP_HOST"] != "smtp.example.com" || m["GOTRUE_SMTP_PORT"] != "587" || m["GOTRUE_SMTP_PASS"] != "secret" ||
		m["GOTRUE_SMTP_ADMIN_EMAIL"] != "noreply@example.com" {
		t.Fatalf("got %v", m)
	}
	if _, ok := m["GOTRUE_SMTP_USER"]; ok {
		t.Fatal("empty user must stay unset")
	}
}
