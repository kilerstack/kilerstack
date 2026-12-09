package runner

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseStatCPU(t *testing.T) {
	// comm with spaces and parentheses must not shift the fields
	line := "4242 (de no (x) y) S 1 4242 4242 0 -1 4194560 100 0 0 0 150 50 0 0 20 0 8 0 12345 1000000 5000 18446744073709551615"
	ms, ok := parseStatCPU([]byte(line))
	if !ok || ms != 2000 { // (150 + 50) ticks at 100 Hz
		t.Fatalf("got %d %v", ms, ok)
	}
	if _, ok := parseStatCPU([]byte("garbage")); ok {
		t.Fatal("garbage must not parse")
	}
	if _, ok := parseStatCPU([]byte("1 (a) S 1 2")); ok {
		t.Fatal("short line must not parse")
	}
}

func TestBadRest(t *testing.T) {
	for rest, want := range map[string]bool{
		"": false, "a/b": false, "a%20b": false, "..": true, "a/../b": true, "%2e%2e/x": true, "./x": true,
		"a\\b": true, "a%5Cb": true,
	} {
		if got := badRest(rest); got != want {
			t.Errorf("badRest(%q) = %v, want %v", rest, got, want)
		}
	}
}

func TestDecodeEnv(t *testing.T) {
	enc := func(v any) string { b, _ := json.Marshal(v); return base64.StdEncoding.EncodeToString(b) }
	m, err := decodeEnv(enc(map[string]any{"A": "1", "B": 2, "C": nil}))
	if err != nil || m["A"] != "1" || m["B"] != "2" || m["C"] != "" {
		t.Fatalf("got %v %v", m, err)
	}
	if m, err := decodeEnv(""); err != nil || m != nil {
		t.Fatalf("empty header: %v %v", m, err)
	}
	if _, err := decodeEnv("***"); err == nil {
		t.Fatal("bad base64 must fail")
	}
	if _, err := decodeEnv(base64.StdEncoding.EncodeToString([]byte("[1]"))); err == nil {
		t.Fatal("non-object must fail")
	}
	if _, err := decodeEnv(strings.Repeat("A", maxEnvHeader+1)); err == nil {
		t.Fatal("oversize header must fail")
	}
}

func TestWorkerEnvIsClosed(t *testing.T) {
	t.Setenv("SECRET_OF_THE_SUPERVISOR", "x")
	cfg := Config{DenoDir: "/deno-dir", RunDir: "/run/fnd"}
	env := workerEnv(cfg, map[string]string{"A": "1", "DENO_DIR": "/evil", "BAD=KEY": "x", "": "x"})
	joined := "\n" + strings.Join(env, "\n") + "\n"
	for _, want := range []string{"\nA=1\n", "\nDENO_DIR=/deno-dir\n"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %q", want, env)
		}
	}
	if strings.Contains(joined, "SECRET_OF_THE_SUPERVISOR") || strings.Contains(joined, "BAD=KEY") {
		t.Errorf("env leaks: %q", env)
	}
	// the fixed DENO_DIR comes last, so it wins
	last := ""
	for _, e := range env {
		if strings.HasPrefix(e, "DENO_DIR=") {
			last = e
		}
	}
	if last != "DENO_DIR=/deno-dir" {
		t.Errorf("last DENO_DIR = %q", last)
	}
}

func TestImportMapAndEntry(t *testing.T) {
	root := t.TempDir()
	fn := filepath.Join(root, "abcd", "hello")
	if err := os.MkdirAll(fn, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := importMapFor(root, "abcd", "hello"); got != "" {
		t.Fatalf("no map yet, got %q", got)
	}
	_ = os.WriteFile(filepath.Join(root, "abcd", "deno.json"), []byte("{}"), 0o644)
	if got := importMapFor(root, "abcd", "hello"); got != filepath.Join(root, "abcd", "deno.json") {
		t.Fatalf("project map, got %q", got)
	}
	_ = os.WriteFile(filepath.Join(fn, "import_map.json"), []byte("{}"), 0o644)
	if got := importMapFor(root, "abcd", "hello"); got != filepath.Join(fn, "import_map.json") {
		t.Fatalf("function map wins, got %q", got)
	}
	if _, err := entryFor(fn); err == nil {
		t.Fatal("no entry yet")
	}
	_ = os.WriteFile(filepath.Join(fn, "index.mjs"), []byte(""), 0o644)
	if e, err := entryFor(fn); err != nil || filepath.Base(e) != "index.mjs" {
		t.Fatalf("entry %q %v", e, err)
	}
}

func TestLoadConfigMinimums(t *testing.T) {
	t.Setenv("GB_FN_MEMORY_MB", "1")
	t.Setenv("GB_FN_TIMEOUT_MS", "5")
	t.Setenv("GB_FN_MAX_PARALLELISM", "0")
	t.Setenv("GB_FN_IDLE_SEC", "0")
	c := LoadConfig()
	if c.MemoryMB != 16 || c.TimeoutMS != 1000 || c.MaxWorkers != 1 || c.IdleTimeout.Seconds() != 1 {
		t.Fatalf("%+v", c)
	}
	if c.rssCapBytes() <= uint64(c.MemoryMB)<<20 {
		t.Fatal("rss cap must be above the heap limit")
	}
}

func TestIsNotFound(t *testing.T) {
	for line, want := range map[string]bool{
		`Import 'file:///f/p/deno.json' failed, not found.`:             true,
		`[fnd-boot-error] Module not found "file:///x/_shared/cors.ts"`: true,
		`error: No such file or directory (os error 2)`:                 true,
		`SyntaxError: Unexpected token ';'`:                             false,
	} {
		if got := isNotFound([]string{line}); got != want {
			t.Errorf("isNotFound(%q) = %v, want %v", line, got, want)
		}
	}
}
