package functions

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestSecretVisible(t *testing.T) {
	all := secret{name: "A"}
	only := secret{name: "B", functions: []string{"pay"}}
	for _, c := range []struct {
		sc       secret
		slug     string
		isolated bool
		want     bool
	}{
		{all, "hello", false, true},   // no list: every normal function
		{all, "pay", true, false},     // no list: never an isolated one
		{only, "pay", true, true},     // named, isolated
		{only, "pay", false, true},    // named, normal
		{only, "hello", false, false}, // a list does not leak to other functions
		{only, "other", true, false},
	} {
		if got := secretVisible(c.sc, c.slug, c.isolated); got != c.want {
			t.Errorf("%s for %s (isolated=%v): got %v", c.sc.name, c.slug, c.isolated, got)
		}
	}
}

func TestBuildEnv(t *testing.T) {
	b := baseEnv{url: "http://gw/p/abcd", anonKey: "anon", serviceKey: "service", dbURL: "postgresql://x"}
	secrets := []secret{
		{name: "GLOBAL", value: "g"},
		{name: "PAY_KEY", value: "p", functions: []string{"pay"}},
		{name: "MAIL_KEY", value: "m", functions: []string{"mail"}},
		{name: "SUPABASE_URL", value: "evil"}, // reserved: never wins
	}
	normal := buildEnv(b, secrets, "hello", false)
	want := map[string]string{
		"GLOBAL": "g", "SUPABASE_URL": "http://gw/p/abcd", "SUPABASE_ANON_KEY": "anon",
		"SUPABASE_SERVICE_ROLE_KEY": "service", "SUPABASE_DB_URL": "postgresql://x",
	}
	if !reflect.DeepEqual(normal, want) {
		t.Errorf("normal function env = %v", normal)
	}
	iso := buildEnv(b, secrets, "pay", true)
	want = map[string]string{"PAY_KEY": "p", "SUPABASE_URL": "http://gw/p/abcd", "SUPABASE_ANON_KEY": "anon"}
	if !reflect.DeepEqual(iso, want) {
		t.Errorf("isolated function env = %v", iso)
	}
	// A normal function named by a list sees that secret too.
	if env := buildEnv(b, secrets, "mail", false); env["MAIL_KEY"] != "m" || env["GLOBAL"] != "g" || env["PAY_KEY"] != "" {
		t.Errorf("named normal function env = %v", env)
	}
}

func TestEncodeEnvHash(t *testing.T) {
	a, _ := encodeEnv(map[string]string{"A": "1", "B": "2"})
	b, _ := encodeEnv(map[string]string{"B": "2", "A": "1"})
	c, _ := encodeEnv(map[string]string{"A": "1"})
	if a != b {
		t.Error("same env must give the same header and hash")
	}
	if a.hash == c.hash {
		t.Error("another env must give another hash")
	}
}

func TestParseTargets(t *testing.T) {
	if got, err := parseTargets(nil); got != nil || err != nil {
		t.Errorf("absent: %v %v", got, err)
	}
	got, err := parseTargets(json.RawMessage(`null`))
	if err != nil || got == nil || got.Functions != nil {
		t.Errorf("null: %+v %v", got, err)
	}
	got, err = parseTargets(json.RawMessage(`["b","a","b"]`))
	if err != nil || !reflect.DeepEqual(got.Functions, []string{"a", "b"}) {
		t.Errorf("list: %+v %v", got, err)
	}
	for _, bad := range []string{`[]`, `["../x"]`, `["a b"]`, `"a"`, `[1]`} {
		if _, err := parseTargets(json.RawMessage(bad)); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
}
