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
