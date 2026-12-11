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

// PLUGIN_* secrets reach only the functions of their plugin (owned.go), never
// a normal function, not even one their list names.
func TestBuildEnvSkipsPluginSecrets(t *testing.T) {
	b := baseEnv{url: "u", anonKey: "a", serviceKey: "s", dbURL: "d"}
	secrets := []secret{{name: "PLUGIN_X_KEY", value: "p", functions: []string{"hello"}}, {name: "PLUGIN_Y_KEY", value: "q"}}
	for _, iso := range []bool{false, true} {
		env := buildEnv(b, secrets, "hello", iso)
		if _, ok := env["PLUGIN_X_KEY"]; ok {
			t.Fatalf("isolated=%v: a plugin secret reached a normal function", iso)
		}
		if _, ok := env["PLUGIN_Y_KEY"]; ok {
			t.Fatalf("isolated=%v: a plugin secret without a list reached a normal function", iso)
		}
	}
}

func TestEncodeEnvHash(t *testing.T) {
	a, _ := encodeEnv(map[string]string{"A": "1", "B": "2"})
	b, _ := encodeEnv(map[string]string{"B": "2", "A": "1"})
	c, _ := encodeEnv(map[string]string{"A": "1"})
	if a.hash != b.hash || a.header != b.header {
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

func TestNetHeader(t *testing.T) {
	self := "http://host.docker.internal:8301/p/abcd"
	for _, c := range []struct {
		allow    []string
		isolated bool
		want     string
	}{
		{nil, false, ""}, // any host: no header
		{[]string{}, false, "-"},
		{[]string{"api.example.com"}, false, "api.example.com"},
		{nil, true, "host.docker.internal:8301"}, // isolated without a list: no network but the project
		{[]string{}, true, "host.docker.internal:8301"},
		{[]string{"api.example.com"}, true, "api.example.com,host.docker.internal:8301"},
		{[]string{"host.docker.internal:8301"}, true, "host.docker.internal:8301"},
	} {
		if got := netHeader(c.allow, self, c.isolated); got != c.want {
			t.Errorf("%v isolated=%v: got %q, want %q", c.allow, c.isolated, got, c.want)
		}
	}
}

func TestVersionTokenCoversNet(t *testing.T) {
	f := &Function{Version: 3}
	env, _ := encodeEnv(map[string]string{"A": "1"})
	a, b, c := versionToken(f, env, ""), versionToken(f, env, "-"), versionToken(f, env, "a.com")
	if a == b || b == c || a == c {
		t.Fatalf("tokens must differ: %s %s %s", a, b, c)
	}
	if a != f.token()+"."+env.hash[:8] {
		t.Fatalf("without a list the token is the old one: %s", a)
	}
}

func TestParseNetAllow(t *testing.T) {
	if l, err := parseNetAllow(nil); l != nil || err != nil {
		t.Errorf("absent: %v %v", l, err)
	}
	if l, err := parseNetAllow(json.RawMessage(`null`)); l != nil || err != nil {
		t.Errorf("null: %v %v", l, err)
	}
	if l, err := parseNetAllow(json.RawMessage(`[]`)); l == nil || len(l) != 0 || err != nil {
		t.Errorf("empty: %v %v", l, err)
	}
	l, err := parseNetAllow(json.RawMessage(`["API.example.com","api.example.com","10.0.0.1:8080"]`))
	if err != nil || !reflect.DeepEqual(l, []string{"api.example.com", "10.0.0.1:8080"}) {
		t.Errorf("list: %v %v", l, err)
	}
	for _, bad := range []string{`["*.example.com"]`, `["https://a.com"]`, `"a.com"`, `[1]`} {
		if _, err := parseNetAllow(json.RawMessage(bad)); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
}
