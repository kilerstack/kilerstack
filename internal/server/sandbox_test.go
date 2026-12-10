package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPanelOriginSandbox(t *testing.T) {
	h := panelOriginSandbox(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Content-Security-Policy", "default-src 'self'") // a function's own policy
		_, _ = w.Write([]byte("<script>fetch('/api/admin/projects')</script>"))
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/p/abcd/functions/v1/page", nil))
	csp := rec.Header().Values("Content-Security-Policy")
	if len(csp) != 2 || !strings.HasPrefix(csp[0], "sandbox") {
		t.Fatalf("the sandbox policy must stay next to the function's own: %q", csp)
	}
	if strings.Contains(csp[0], "allow-same-origin") {
		t.Fatal("the page must not keep the panel origin")
	}
}
