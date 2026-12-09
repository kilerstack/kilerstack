package project

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kilerstack/kilerstack/internal/config"
)

func testManager(authMode string) *Manager {
	return &Manager{Cfg: &config.Config{Instance: "t", PortStart: 9000, PortEnd: 9999, DBPassword: "pw", AuthMode: authMode,
		PublicURL: "http://127.0.0.1:9000", Listen: "127.0.0.1:9000"}}
}

func TestResolveAuthMode(t *testing.T) {
	for _, c := range []struct{ stored, def, want string }{
		{"", "container", AuthContainer},
		{"", "builtin", AuthBuiltin},
		{AuthBuiltin, "container", AuthBuiltin},
		{AuthContainer, "builtin", AuthContainer},
		{"junk", "container", AuthContainer},
	} {
		p := &Project{AuthMode: c.stored}
		testManager(c.def).resolveAuthMode(p)
		if p.AuthMode != c.want {
			t.Errorf("stored %q default %q: got %q, want %q", c.stored, c.def, p.AuthMode, c.want)
		}
	}
}

// The in-process GoTrue gets the same settings as the container. Only the
// database URL and the host.docker.internal names differ.
func TestAuthEnvInProcessMatchesContainer(t *testing.T) {
	m := testManager("builtin")
	p := &Project{Ref: "abcd", DBName: "p_abcd", JWTSecret: strings.Repeat("s", 40), AuthPort: 9011}
	extra := map[string]string{
		"GOTRUE_SMTP_HOST":                    "host.docker.internal",
		"GOTRUE_SMTP_PORT":                    "2525",
		"GOTRUE_MAILER_TEMPLATES_RECOVERY":    "http://host.docker.internal:9000/p/abcd/_tpl/recovery?v=1",
		"GOTRUE_JWT_SECRET":                   "must-not-override",
		"GOTRUE_DB_DATABASE_URL":              "postgres://evil",
		"GOTRUE_RATE_LIMIT_HEADER":            "off",
		"GOTRUE_EXTERNAL_GITHUB_CLIENT_ID":    "id",
		"GOTRUE_EXTERNAL_GITHUB_REDIRECT_URI": "http://host.docker.internal:9000/cb",
	}
	box := m.authEnv(p, extra, false)
	in := m.authEnv(p, extra, true)

	if got := in["GOTRUE_DB_DATABASE_URL"]; !strings.HasPrefix(got, "postgres://supabase_auth_admin:pw@127.0.0.1:9001/p_abcd") {
		t.Errorf("in-process DSN = %q", got)
	}
	if got := box["GOTRUE_DB_DATABASE_URL"]; !strings.Contains(got, "@ks-t-db:5432/p_abcd") {
		t.Errorf("container DSN = %q", got)
	}
	if in["GOTRUE_JWT_SECRET"] != p.JWTSecret || in["GOTRUE_DB_DATABASE_URL"] == "postgres://evil" {
		t.Error("project_env must not override protected settings")
	}
	if _, ok := in["GOTRUE_RATE_LIMIT_HEADER"]; ok {
		t.Error(`"off" must remove GOTRUE_RATE_LIMIT_HEADER`)
	}
	if in["GOTRUE_SMTP_HOST"] != "127.0.0.1" || box["GOTRUE_SMTP_HOST"] != "host.docker.internal" {
		t.Errorf("SMTP host: in-process %q, container %q", in["GOTRUE_SMTP_HOST"], box["GOTRUE_SMTP_HOST"])
	}
	if got := in["GOTRUE_MAILER_TEMPLATES_RECOVERY"]; got != "http://127.0.0.1:9000/p/abcd/_tpl/recovery?v=1" {
		t.Errorf("template URL = %q", got)
	}
	if got := in["GOTRUE_EXTERNAL_GITHUB_REDIRECT_URI"]; got != "http://127.0.0.1:9000/cb" {
		t.Errorf("redirect URI = %q", got)
	}
	// every other key is identical
	for k, v := range box {
		switch k {
		case "GOTRUE_DB_DATABASE_URL", "GOTRUE_SMTP_HOST", "GOTRUE_MAILER_TEMPLATES_RECOVERY", "GOTRUE_EXTERNAL_GITHUB_REDIRECT_URI", "GOTRUE_RATE_LIMIT_HEADER":
			continue
		}
		if in[k] != v {
			t.Errorf("%s differs: %q vs %q", k, in[k], v)
		}
	}
}

func TestHandlerTransport(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Add("Set-Cookie", "a=1")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(r.Method + " " + r.URL.Path + " " + string(b)))
	})
	req := httptest.NewRequest("POST", "http://x.local/signup", strings.NewReader("hello"))
	resp, err := HandlerTransport{H: h}.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 201 || string(b) != "POST /signup hello" || resp.Header.Get("Content-Type") != "application/json" || resp.ContentLength != int64(len(b)) {
		t.Fatalf("got %d %q %v", resp.StatusCode, b, resp.Header)
	}
	// a handler that writes nothing answers 200 with no body
	resp, err = HandlerTransport{H: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}.RoundTrip(httptest.NewRequest("GET", "http://x.local/", nil))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("empty handler: %v %v", resp, err)
	}
}
