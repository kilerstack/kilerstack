package functions

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kilerstack/kilerstack/internal/gateway"
)

func TestMetricsCountAndRanges(t *testing.T) {
	m := &fnMetrics{st: gateway.NewStatStore()}
	m.record("r", "f", "POST", "/", 200, 10*time.Millisecond)
	m.record("r", "f", "POST", "/", 404, 30*time.Millisecond)
	m.record("r", "f", "GET", "/x", 503, 50*time.Millisecond)
	v := m.view("r", "f", "1h")
	if v.Calls != 3 || v.C4 != 1 || v.C5 != 1 || v.MaxMs != 50 || len(v.Points) != 60 {
		t.Fatalf("view = %+v", v)
	}
	if v.AvgMs < 29 || v.AvgMs > 31 {
		t.Errorf("avg = %v", v.AvgMs)
	}
	var sum uint32
	for _, p := range v.Points {
		sum += p.Calls
	}
	if sum != 3 {
		t.Errorf("points sum %d", sum)
	}
	if got := len(m.view("r", "f", "15m").Points); got != 15 {
		t.Errorf("15m points = %d", got)
	}
	if got := len(m.view("r", "f", "1d").Points); got != 60 {
		t.Errorf("1d points = %d", got)
	}
	if got := m.view("r", "f", "bogus").Range; got != "1h" {
		t.Errorf("unknown range = %q", got)
	}
	if v := m.view("r", "other", "1h"); v.Calls != 0 || v.LastCall != nil {
		t.Errorf("unknown function: %+v", v)
	}
	if ev := m.recent("r", "f", 2); len(ev) != 2 || ev[0].Status != 503 {
		t.Errorf("recent = %+v", ev)
	}
	m.forget("r", "f")
	if m.view("r", "f", "1h").Calls != 0 {
		t.Error("forget keeps data")
	}
}

func TestMetricsEventRing(t *testing.T) {
	m := &fnMetrics{st: gateway.NewStatStore()}
	for i := 0; i < gateway.StatMaxEvents+50; i++ {
		m.record("r", "f", "GET", "/", 200, time.Millisecond)
	}
	if got := len(m.recent("r", "f", 1000)); got != gateway.StatMaxEvents {
		t.Fatalf("ring holds %d", got)
	}
}

func zipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for n, d := range files {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(d))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestNormalizeArchiveZip(t *testing.T) {
	r, err := normalizeArchive(bytes.NewReader(zipBytes(t, map[string]string{"hello/index.ts": "x", "_shared/a.ts": "y"})))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := Extract(r, dir); err != nil {
		t.Fatal(err)
	}
	lay, err := Scan(dir)
	if err != nil || len(lay.Functions) != 1 || lay.Functions[0] != "hello" {
		t.Fatalf("layout %+v %v", lay, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "_shared", "a.ts")); string(b) != "y" {
		t.Errorf("shared file = %q", b)
	}
}

func TestNormalizeArchivePassesGzipThrough(t *testing.T) {
	in := []byte{0x1f, 0x8b, 8, 0, 1, 2, 3, 4}
	r, err := normalizeArchive(bytes.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	if !bytes.Equal(got, in) {
		t.Errorf("gzip bytes changed: %v", got)
	}
	// shorter than the magic: unchanged too
	r, _ = normalizeArchive(bytes.NewReader([]byte("PK")))
	if got, _ := io.ReadAll(r); string(got) != "PK" {
		t.Errorf("short input = %q", got)
	}
}

func TestNormalizeArchiveRejects(t *testing.T) {
	r, err := normalizeArchive(bytes.NewReader(zipBytes(t, map[string]string{"../evil/index.ts": "x"})))
	if err != nil {
		t.Fatal(err)
	}
	var ae *ArchiveError
	if err := Extract(r, t.TempDir()); !errors.As(err, &ae) {
		t.Errorf("a zip with .. must be refused, got %v", err)
	}
	if _, err := normalizeArchive(bytes.NewReader([]byte("PK\x03\x04 broken"))); err == nil {
		t.Error("a broken zip must give an error")
	}
}

func TestAllowedSource(t *testing.T) {
	ok := []string{"hello/index.ts", "hello/lib/x.ts", "_shared/cors.ts", "_shared/a/b.ts", "deno.json"}
	bad := []string{"", "/etc/passwd", "../x", "hello/../echo/index.ts", "echo/index.ts", "hello", "hello/", "_shared", ".env", "hello/.env", "a\\b", "hello//x"}
	for _, p := range ok {
		if !allowedSource(p, "hello") {
			t.Errorf("%q should be allowed", p)
		}
	}
	for _, p := range bad {
		if allowedSource(p, "hello") {
			t.Errorf("%q must be refused", p)
		}
	}
}

func TestInvokeHelpers(t *testing.T) {
	if !hasCtl("a\nb") || hasCtl("a b\t") {
		t.Error("hasCtl")
	}
	for _, h := range []string{"Content-Type", "X-Custom", "x_y"} {
		if !headerNameRe.MatchString(h) {
			t.Errorf("%q should be a header name", h)
		}
	}
	for _, h := range []string{"Bad Name", "a:b", "", "x\ny"} {
		if headerNameRe.MatchString(h) {
			t.Errorf("%q must not be a header name", h)
		}
	}
	if !uuidRe.MatchString("11111111-1111-4111-8111-111111111111") || uuidRe.MatchString("x") {
		t.Error("uuidRe")
	}
	for _, p := range []string{"/a/../b", "/..", "/%2e%2e/x", "/a\\b"} {
		if !badTail(p) {
			t.Errorf("badTail(%q) = false", p)
		}
	}
}
