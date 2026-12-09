package functions

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/kilerstack/kilerstack/internal/project"
)

type entry struct {
	name, body string
	typ        byte
	link       string
}

func makeTar(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o644, Size: int64(len(e.body)), Linkname: e.link}
		if typ == tar.TypeDir {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestExtractAndScan(t *testing.T) {
	dir := t.TempDir()
	data := makeTar(t,
		entry{name: "./", typ: tar.TypeDir},
		entry{name: "./hello/index.ts", body: "export {}"},
		entry{name: "hello/lib/util.ts", body: "x"},
		entry{name: "world/index.js", body: "y"},
		entry{name: "_shared/cors.ts", body: "z"},
		entry{name: "import_map.json", body: "{}"},
		entry{name: "tests/a.test.ts", body: "t"},
		entry{name: ".env", body: "SECRET=1"},
		entry{name: ".git/config", body: "x"},
		entry{name: "hello/.DS_Store", body: "x"},
	)
	if err := Extract(bytes.NewReader(data), dir); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{".env", ".git", "hello/.DS_Store"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); err == nil {
			t.Errorf("%s must be skipped", gone)
		}
	}
	l, err := Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"hello", "world"}; !reflect.DeepEqual(l.Functions, want) {
		t.Errorf("functions = %v, want %v", l.Functions, want)
	}
	if want := []string{"_shared", "import_map.json", "tests"}; !reflect.DeepEqual(l.Shared, want) {
		t.Errorf("shared = %v, want %v", l.Shared, want)
	}
}

func TestScanNestedRoot(t *testing.T) {
	dir := t.TempDir()
	data := makeTar(t, entry{name: "supabase/functions/hello/index.ts", body: "x"}, entry{name: "supabase/config.toml", body: "x"})
	if err := Extract(bytes.NewReader(data), dir); err != nil {
		t.Fatal(err)
	}
	l, err := Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(l.Functions, []string{"hello"}) || l.Root != filepath.Join(dir, "supabase", "functions") {
		t.Errorf("layout = %+v", l)
	}
}

func TestExtractRefuses(t *testing.T) {
	cases := map[string][]entry{
		"parent dir":  {{name: "../x/index.ts", body: "x"}},
		"deep parent": {{name: "a/../../x/index.ts", body: "x"}},
		"absolute":    {{name: "/etc/x", body: "x"}},
		"symlink":     {{name: "a/l", typ: tar.TypeSymlink, link: "/etc/passwd"}},
		"hardlink":    {{name: "a/l", typ: tar.TypeLink, link: "b"}},
		"duplicate":   {{name: "a/index.ts", body: "1"}, {name: "a/index.ts", body: "2"}},
		"fifo":        {{name: "a/f", typ: tar.TypeFifo}},
	}
	for name, entries := range cases {
		err := Extract(bytes.NewReader(makeTar(t, entries...)), t.TempDir())
		var ae *ArchiveError
		if !errors.As(err, &ae) {
			t.Errorf("%s: want ArchiveError, got %v", name, err)
		}
	}
	var ae *ArchiveError
	if err := Extract(strings.NewReader("plain text"), t.TempDir()); !errors.As(err, &ae) {
		t.Errorf("not gzip: got %v", err)
	}
}

func TestScanErrors(t *testing.T) {
	dir := t.TempDir()
	if err := Extract(bytes.NewReader(makeTar(t, entry{name: "readme.md", body: "x"})), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Scan(dir); err == nil {
		t.Error("an archive without a function must fail")
	}
	dir = t.TempDir()
	if err := Extract(bytes.NewReader(makeTar(t, entry{name: "bad.name/index.ts", body: "x"})), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Scan(dir); err == nil {
		t.Error("bad slug must fail")
	}
}

func TestPackDirRoundTrip(t *testing.T) {
	src := t.TempDir()
	for name, body := range map[string]string{
		"hello/index.ts":    "a",
		"_shared/cors.ts":   "b",
		"deno.json":         "{}",
		".env":              "SECRET",
		"hello/.hidden.txt": "h",
	} {
		p := filepath.Join(src, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(src, "hello", "link")); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := PackDir(src, &buf); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := Extract(&buf, dst); err != nil {
		t.Fatal(err)
	}
	l, err := Scan(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(l.Functions, []string{"hello"}) {
		t.Errorf("functions = %v", l.Functions)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "_shared", "cors.ts")); string(b) != "b" {
		t.Errorf("shared file = %q", b)
	}
	if _, err := os.Stat(filepath.Join(dst, ".env")); err == nil {
		t.Error(".env must not be packed")
	}
}

func TestValidSlug(t *testing.T) {
	for _, s := range []string{"hello", "delete-account", "my_fn2", "A"} {
		if !ValidSlug(s) {
			t.Errorf("%q should be valid", s)
		}
	}
	for _, s := range []string{"", "1abc", "a.b", "a b", "../x", "secrets", "Logs", strings.Repeat("a", 64)} {
		if ValidSlug(s) {
			t.Errorf("%q should be invalid", s)
		}
	}
}

func TestCheckJWT(t *testing.T) {
	secret := strings.Repeat("s", 40)
	sign := func(secret string, claims jwt.MapClaims) string {
		s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	future := time.Now().Add(time.Hour).Unix()
	cases := []struct {
		name, header string
		want         int
	}{
		{"missing", "", 401},
		{"no bearer", "Basic abc", 401},
		{"garbage", "Bearer abc.def.ghi", 401},
		{"anon", "Bearer " + sign(secret, jwt.MapClaims{"role": "anon", "exp": future}), 0},
		{"authenticated", "Bearer " + sign(secret, jwt.MapClaims{"role": "authenticated", "exp": future}), 0},
		{"service", "Bearer " + sign(secret, jwt.MapClaims{"role": "service_role", "exp": future}), 0},
		{"lowercase scheme", "bearer " + sign(secret, jwt.MapClaims{"role": "anon", "exp": future}), 0},
		{"other secret", "Bearer " + sign("x"+secret, jwt.MapClaims{"role": "anon", "exp": future}), 401},
		{"expired", "Bearer " + sign(secret, jwt.MapClaims{"role": "anon", "exp": time.Now().Add(-time.Minute).Unix()}), 401},
		{"no role", "Bearer " + sign(secret, jwt.MapClaims{"exp": future}), 401},
		{"alg none", "Bearer eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0.eyJyb2xlIjoiYW5vbiJ9.", 401}, // gitleaks:allow (unsigned test token)
	}
	for _, c := range cases {
		if got, _ := checkJWT(secret, c.header); got != c.want {
			t.Errorf("%s: status %d, want %d", c.name, got, c.want)
		}
	}
	_ = project.VerifyKey // checkJWT shares the key check with the gateway
}

func TestReservedSecret(t *testing.T) {
	for _, k := range []string{"SUPABASE_URL", "supabase_anon_key", "SUPABASE_X"} {
		if !reservedSecret(k) {
			t.Errorf("%s is reserved", k)
		}
	}
	if reservedSecret("MY_SUPABASE_URL") || reservedSecret("OPENAI_KEY") {
		t.Error("ordinary names are not reserved")
	}
}

func TestFunctionToken(t *testing.T) {
	a := &Function{Version: 1, DeployedAt: time.Unix(100, 0)}
	b := &Function{Version: 1, DeployedAt: time.Unix(101, 0)}
	if a.token() == b.token() {
		t.Error("a redeploy with the same version number must still change the token")
	}
}

func TestBadTail(t *testing.T) {
	bad := []string{"/../guarded", "/%2e%2e/guarded", "/%2E%2e/x", "/a/../../b/c", "/./x", "/%2e/x", "/a\\..\\b", "/x%00", "/x%0a", "/.."}
	for _, p := range bad {
		if !badTail(p) {
			t.Errorf("badTail(%q) = false", p)
		}
	}
	good := []string{"", "/", "/a/b", "/a/..b", "/a/b.c", "/%252e%252e/x", "/a//b", "/...", "/v1/items?x=1"}
	for _, p := range good {
		if badTail(p) {
			t.Errorf("badTail(%q) = true", p)
		}
	}
}
