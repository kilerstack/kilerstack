package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kilerstack/kilerstack/internal/project"
)

// An in-process handler (builtin auth) gets the request through the same
// reverse proxy as a container: path without the prefix, X-Forwarded-*, and the
// gateway owns the CORS headers.
func TestServiceWithInProcessHandler(t *testing.T) {
	var gotPath, gotXFF, gotXFH, gotQuery string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotXFF, gotXFH, gotQuery = r.URL.Path, r.Header.Get("X-Forwarded-For"), r.Header.Get("X-Forwarded-Host"), r.URL.RawQuery
		w.Header().Set("Access-Control-Allow-Origin", "https://evil.example")
		w.Header().Set("X-Test", "1")
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	px := newProxy()
	hd := px.serviceWith("/auth/v1", func(p *project.Project) string { return p.AuthURL() },
		func(*http.Request, *project.Project) (http.Handler, error) { return h, nil })

	r := httptest.NewRequest("POST", "http://abcd.gb.test/auth/v1/token?grant_type=password&apikey=k", nil)
	r.RemoteAddr = "203.0.113.9:4444"
	r.Header.Set("X-Forwarded-For", "6.6.6.6") // a direct client cannot forge it
	w := httptest.NewRecorder()
	hd.ServeProject(w, r, &project.Project{Ref: "abcd", AuthPort: 1})

	if w.Code != http.StatusTeapot || w.Body.String() != `{"ok":true}` {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
	if gotPath != "/token" {
		t.Errorf("path = %q, want /token", gotPath)
	}
	if gotQuery != "grant_type=password" {
		t.Errorf("query = %q: apikey must be dropped", gotQuery)
	}
	if gotXFF != "203.0.113.9" {
		t.Errorf("X-Forwarded-For = %q, want the peer only", gotXFF)
	}
	if gotXFH != "abcd.gb.test" {
		t.Errorf("X-Forwarded-Host = %q", gotXFH)
	}
	if v := w.Header().Get("Access-Control-Allow-Origin"); v != "" {
		t.Errorf("upstream CORS header leaked: %q", v)
	}
	if w.Header().Get("X-Test") != "1" {
		t.Error("other headers must pass")
	}
}

// A project in container mode (inproc returns nil) still goes to the network.
func TestServiceWithNilHandlerDials(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("container:" + r.URL.Path))
	}))
	defer up.Close()
	px := newProxy()
	hd := px.serviceWith("/auth/v1", func(*project.Project) string { return up.URL },
		func(*http.Request, *project.Project) (http.Handler, error) { return nil, nil })
	r := httptest.NewRequest("GET", "http://abcd.gb.test/auth/v1/settings", nil)
	w := httptest.NewRecorder()
	hd.ServeProject(w, r, &project.Project{Ref: "abcd"})
	if w.Body.String() != "container:/settings" {
		t.Fatalf("got %q", w.Body.String())
	}
}
