package panel

import "testing"

func TestSafeNextControlChars(t *testing.T) {
	for _, n := range []string{"/\t/evil.example/x", "//evil.example", "/\\evil.example", "https://evil.example", "/login", "/static/x", "/a\r\nb", "/%2fevil.example", "", "evil", "/\x00x"} {
		if got := safeNext(n); got != "/" {
			t.Errorf("safeNext(%q) = %q, want /", n, got)
		}
	}
	for in, want := range map[string]string{
		"/projects":               "/projects",
		"/projects/x/sql?q=a%20b": "/projects/x/sql?q=a%20b",
		"/projects?view=list":     "/projects?view=list",
		"/%09/x":                  "/%09/x",
	} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}
