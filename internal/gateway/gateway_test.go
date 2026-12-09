package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/config"
)

func testGateway(base string) *Gateway {
	return &Gateway{app: &app.App{Cfg: &config.Config{BaseDomain: base}}}
}

func TestResolvePathMode(t *testing.T) {
	g := testGateway("")
	cases := []struct {
		url, ref, path string
		ok             bool
	}{
		{"/p/abcd/rest/v1/notes?select=id", "abcd", "/rest/v1/notes", true},
		{"/p/abcd/storage/v1/object/b/a%2Fb.txt", "abcd", "/storage/v1/object/b/a%2Fb.txt", true},
		{"/p/abcd", "abcd", "/", true},
		{"/p/", "", "", false},
		{"/rest/v1/notes", "", "", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", c.url, nil)
		ref, path, ok := g.resolve(r)
		if ok != c.ok || ref != c.ref || path != c.path {
			t.Errorf("%s: got %q %q %v, want %q %q %v", c.url, ref, path, ok, c.ref, c.path, c.ok)
		}
	}
}

func TestResolveHostMode(t *testing.T) {
	g := testGateway("base.example.com")
	cases := []struct {
		host, ref string
		ok        bool
	}{
		{"abcd.base.example.com", "abcd", true},
		{"ABCD.Base.Example.com:8000", "abcd", true},
		{"base.example.com", "", false},
		{"a.b.base.example.com", "", false},
		{"abcd.other.com", "", false},
		{"abcd.base.example.com.", "abcd", true},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/rest/v1/x", nil)
		r.Host = c.host
		ref, path, ok := g.resolve(r)
		if ok != c.ok || ref != c.ref || (ok && path != "/rest/v1/x") {
			t.Errorf("%s: got %q %q %v", c.host, ref, path, ok)
		}
		if g.IsProjectHost(r) != c.ok {
			t.Errorf("%s: IsProjectHost = %v", c.host, !c.ok)
		}
	}
}

func TestMatchLongestPrefix(t *testing.T) {
	g := &Gateway{routes: []route{{prefix: "/auth/v1/admin"}, {prefix: "/auth/v1"}, {prefix: "/rest/v1"}}}
	for path, want := range map[string]string{
		"/auth/v1/admin/users": "/auth/v1/admin",
		"/auth/v1/token":       "/auth/v1",
		"/rest/v1":             "/rest/v1",
		"/rest/v1x":            "",
		"/storage/v1/bucket":   "",
	} {
		rt := g.match(path)
		got := ""
		if rt != nil {
			got = rt.prefix
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
}

func TestDropAPIKeyParam(t *testing.T) {
	for in, want := range map[string]string{
		"":                     "",
		"select=id":            "select=id",
		"apikey=abc":           "",
		"apikey=abc&select=id": "select=id",
		"order=a.desc,b&apikey=x&or=(a.eq.1,b.eq.2)": "order=a.desc,b&or=(a.eq.1,b.eq.2)",
		"xapikey=1": "xapikey=1",
	} {
		if got := dropAPIKeyParam(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestPreflight(t *testing.T) {
	r := httptest.NewRequest("OPTIONS", "/p/abcd/rest/v1/x", nil)
	r.Header.Set("Origin", "https://app.example.com")
	r.Header.Set("Access-Control-Request-Method", "POST")
	r.Header.Set("Access-Control-Request-Headers", "x-foo")
	if !isPreflight(r) {
		t.Fatal("not detected as preflight")
	}
	w := httptest.NewRecorder()
	setCORS(w)
	answerPreflight(w, r)
	if w.Code != http.StatusNoContent {
		t.Errorf("status %d", w.Code)
	}
	if got := w.Header().Get("Access-Control-Allow-Headers"); !contains(got, "x-foo") || !contains(got, "apikey") {
		t.Errorf("allow headers %q", got)
	}
	// A plain OPTIONS without the request method goes upstream.
	r2 := httptest.NewRequest("OPTIONS", "/x", nil)
	r2.Header.Set("Origin", "https://app.example.com")
	if isPreflight(r2) {
		t.Error("plain OPTIONS must not be a preflight")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestAuthNeedsNoAPIKey(t *testing.T) {
	for path, want := range map[string]bool{
		"/auth/v1/verify": true, "/auth/v1/callback": true, "/auth/v1/authorize": true,
		"/auth/v1/token": false, "/auth/v1/verify/x": false, "/auth/v1/admin/users": false,
	} {
		if got := authNeedsNoAPIKey(httptest.NewRequest("GET", path, nil)); got != want {
			t.Errorf("%s: got %v", path, got)
		}
	}
}
