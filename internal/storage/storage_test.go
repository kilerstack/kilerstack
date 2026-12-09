package storage

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/kilerstack/kilerstack/internal/project"
)

func TestValidObjectName(t *testing.T) {
	good := []string{"a.txt", "dir/a.txt", "a b/ü.txt", ".emptyFolderPlaceholder", "a/b/c/d"}
	bad := []string{"", "/a", "a/", "a//b", "a/../b", "..", ".", "./a", "a/./b", "a\x00b", "a\nb", strings.Repeat("x", 1025), "\xff"}
	for _, n := range good {
		if err := validObjectName(n); err != nil {
			t.Errorf("%q should be valid: %v", n, err)
		}
	}
	for _, n := range bad {
		if err := validObjectName(n); err == nil {
			t.Errorf("%q should be invalid", n)
		}
	}
}

func TestValidBucketID(t *testing.T) {
	for _, id := range []string{"pub", "my-bucket", "my_bucket.2", "Docs 1", "_x"} {
		if validBucketID(id) != nil {
			t.Errorf("%q should be valid", id)
		}
	}
	for _, id := range []string{"", ".", "..", ".tmp", "a/b", "../x", "a\\b", "-x", strings.Repeat("a", 101)} {
		if validBucketID(id) == nil {
			t.Errorf("%q should be invalid", id)
		}
	}
}

func TestParseSize(t *testing.T) {
	cases := map[string]int64{"1024": 1024, "1KB": 1024, "1MB": 1 << 20, "1.5 MB": 3 << 19, "2gb": 2 << 30, "10B": 10}
	for in, want := range cases {
		got, err := parseSize(in)
		if err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "-1MB", "MB"} {
		if _, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) should fail", in)
		}
	}
}

func TestMimeAllowed(t *testing.T) {
	if !mimeAllowed(nil, "anything/x") {
		t.Error("empty list allows all")
	}
	list := []string{"image/*", "text/plain"}
	for ct, want := range map[string]bool{
		"image/png": true, "IMAGE/JPEG": true, "text/plain; charset=utf-8": true,
		"application/json": false, "text/html": false, "imagex/png": false,
	} {
		if got := mimeAllowed(list, ct); got != want {
			t.Errorf("mimeAllowed(%q) = %v, want %v", ct, got, want)
		}
	}
}

func testProject() *project.Project {
	return &project.Project{Ref: "abcdefghij", JWTSecret: strings.Repeat("s", 40)}
}

func TestSignedTokens(t *testing.T) {
	p := testProject()
	tok, err := signToken(p, signedClaims{URL: "b/a.txt", Kind: kindDownload}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := verifyToken(p, tok, kindDownload, "b", "a.txt"); e != nil {
		t.Fatalf("valid token rejected: %v", e)
	}
	if _, e := verifyToken(p, tok, kindUpload, "b", "a.txt"); e == nil {
		t.Error("download token accepted as upload token")
	}
	if _, e := verifyToken(p, tok, kindDownload, "b", "other.txt"); e == nil {
		t.Error("token accepted for another object")
	}
	other := &project.Project{Ref: "zzzzzzzzzz", JWTSecret: strings.Repeat("t", 40)}
	if _, e := verifyToken(other, tok, kindDownload, "b", "a.txt"); e == nil {
		t.Error("token accepted by another project")
	}
	expired, _ := signToken(p, signedClaims{URL: "b/a.txt", Kind: kindDownload}, -time.Minute)
	if _, e := verifyToken(p, expired, kindDownload, "b", "a.txt"); e == nil {
		t.Error("expired token accepted")
	}
	// A signed-URL token has no role, so it is not usable as an API key or user JWT.
	r := httptest.NewRequest(http.MethodGet, "/storage/v1/bucket", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	if _, e := actorFromRequest(r, p); e == nil {
		t.Error("signed URL token accepted as Authorization")
	}
	// none-algorithm and wrong-secret tokens are refused.
	none, _ := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{"role": "service_role", "exp": time.Now().Add(time.Hour).Unix()}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	r.Header.Set("Authorization", "Bearer "+none)
	if _, e := actorFromRequest(r, p); e == nil {
		t.Error("alg none accepted")
	}
}

func TestActorFromRequest(t *testing.T) {
	p := testProject()
	mk := func(claims jwt.MapClaims, secret string) string {
		s, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
		return s
	}
	exp := time.Now().Add(time.Hour).Unix()
	req := func(tok string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/storage/v1/bucket", nil)
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		return r
	}
	if a, e := actorFromRequest(req(""), p); e != nil || a.Role != RoleAnon {
		t.Errorf("no header should be anon, got %v %v", a, e)
	}
	a, e := actorFromRequest(req(mk(jwt.MapClaims{"role": "authenticated", "sub": "6f1c1d52-0000-4000-8000-000000000001", "email": "x@y.z", "exp": exp}, p.JWTSecret)), p)
	if e != nil || a.Role != RoleAuthenticated || a.Sub == "" || a.Email != "x@y.z" || !strings.Contains(a.claims, `"sub"`) {
		t.Errorf("authenticated token: %+v %v", a, e)
	}
	if a.ownerArg() == nil {
		t.Error("uuid sub should be an owner")
	}
	for name, tok := range map[string]string{
		"wrong secret": mk(jwt.MapClaims{"role": "service_role", "exp": exp}, "x"+p.JWTSecret),
		"no exp":       mk(jwt.MapClaims{"role": "service_role"}, p.JWTSecret),
		"expired":      mk(jwt.MapClaims{"role": "authenticated", "exp": time.Now().Add(-time.Hour).Unix()}, p.JWTSecret),
		"postgres":     mk(jwt.MapClaims{"role": "postgres", "exp": exp}, p.JWTSecret),
		"no role":      mk(jwt.MapClaims{"sub": "x", "exp": exp}, p.JWTSecret),
		"garbage":      "not.a.jwt",
	} {
		if _, e := actorFromRequest(req(tok), p); e == nil {
			t.Errorf("%s: token accepted", name)
		}
	}
}

func TestParseUploadMultipart(t *testing.T) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("cacheControl", "7200")
	_ = mw.WriteField("metadata", `{"k":"v"}`)
	hd := make(map[string][]string)
	hd["Content-Disposition"] = []string{`form-data; name=""; filename="blob"`}
	hd["Content-Type"] = []string{"image/png"}
	fw, _ := mw.CreatePart(hd)
	_, _ = fw.Write([]byte("PNGDATA"))
	_ = mw.Close()
	r := httptest.NewRequest(http.MethodPost, "/x", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	u, err := parseUpload(r)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(u.body)
	if string(b) != "PNGDATA" || u.contentType != "image/png" || u.cacheControl != "max-age=7200" || string(u.userMeta) != `{"k":"v"}` {
		t.Errorf("got body=%q ct=%q cc=%q meta=%q", b, u.contentType, u.cacheControl, u.userMeta)
	}
}

func TestParseUploadRaw(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("hello"))
	r.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	r.Header.Set("Cache-Control", "max-age=60")
	u, err := parseUpload(r)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(u.body)
	if string(b) != "hello" || u.contentType != "text/plain;charset=UTF-8" || u.cacheControl != "max-age=60" {
		t.Errorf("got body=%q ct=%q cc=%q", b, u.contentType, u.cacheControl)
	}
}

func TestSkipAPIKey(t *testing.T) {
	cases := []struct {
		method, url string
		want        bool
	}{
		{"GET", "/storage/v1/object/public/b/a.txt", true},
		{"HEAD", "/storage/v1/object/public/b/a.txt", true},
		{"POST", "/storage/v1/object/public/b/a.txt", false},
		{"GET", "/storage/v1/object/sign/b/a.txt?token=x", true},
		{"GET", "/storage/v1/object/sign/b/a.txt", false},
		{"POST", "/storage/v1/object/sign/b/a.txt?token=x", false},
		{"PUT", "/storage/v1/object/upload/sign/b/a.txt?token=x", true},
		{"POST", "/storage/v1/object/upload/sign/b/a.txt?token=x", false},
		{"GET", "/storage/v1/object/authenticated/b/a.txt", false},
		{"GET", "/storage/v1/object/b/a.txt", false},
		{"GET", "/storage/v1/bucket", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.url, nil)
		if got := skipAPIKey(r); got != c.want {
			t.Errorf("%s %s: got %v, want %v", c.method, c.url, got, c.want)
		}
	}
}

// File paths are built from validated parts only, so they stay inside root.
func TestFilePathStaysInRoot(t *testing.T) {
	root := t.TempDir()
	s := &Service{root: root}
	good, err := s.filePath("abcdefghij", "pub", "6f1c1d52-0000-4000-8000-000000000001")
	if err != nil || !strings.HasPrefix(good, root+string(os.PathSeparator)) {
		t.Fatalf("good path: %q %v", good, err)
	}
	if want := filepath.Join(root, "abcdefghij", "pub", "6f1c1d52-0000-4000-8000-000000000001"); good != want {
		t.Errorf("got %q want %q", good, want)
	}
	for _, c := range [][3]string{
		{"abcdefghij", "pub", "../../etc/passwd"},
		{"abcdefghij", "..", "6f1c1d52-0000-4000-8000-000000000001"},
		{"abcdefghij", "a/b", "6f1c1d52-0000-4000-8000-000000000001"},
		{"../x", "pub", "6f1c1d52-0000-4000-8000-000000000001"},
		{"abcdefghij", "pub", ""},
	} {
		if p, err := s.filePath(c[0], c[1], c[2]); err == nil {
			t.Errorf("%v accepted: %q", c, p)
		}
	}
}

func TestNewTempAndPlace(t *testing.T) {
	s := &Service{root: t.TempDir()}
	f, err := s.newTemp("abcdefghij")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("x")
	f.Close()
	v := newUUID()
	if !uuidRe.MatchString(v) {
		t.Fatalf("bad uuid %q", v)
	}
	dst, err := s.place(f.Name(), "abcdefghij", "pub", v)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "x" {
		t.Errorf("content %q", b)
	}
}

func TestEscapeLike(t *testing.T) {
	if got := escapeLike(`a_b%c\d`); got != `a\_b\%c\\d` {
		t.Errorf("got %q", got)
	}
}

func TestDecodeSizeLimit(t *testing.T) {
	for in, want := range map[string]int64{`1048576`: 1 << 20, `"1MB"`: 1 << 20, `1.5e3`: 1500, `"2KB"`: 2048} {
		got, err := decodeSizeLimit([]byte(in))
		if err != nil || got == nil || *got != want {
			t.Errorf("decodeSizeLimit(%s) = %v, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{``, `null`, `""`} {
		if got, err := decodeSizeLimit([]byte(in)); err != nil || got != nil {
			t.Errorf("decodeSizeLimit(%q) = %v, %v; want nil", in, got, err)
		}
	}
	if _, err := decodeSizeLimit([]byte(`"abc"`)); err == nil {
		t.Error("bad size accepted")
	}
}
