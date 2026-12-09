package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestStdServeURLs(t *testing.T) {
	proj := t.TempDir()
	fn := filepath.Join(proj, "f")
	must := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must(filepath.Join(fn, "index.ts"), `import { serve } from "https://deno.land/std@0.168.0/http/server.ts"`)
	must(filepath.Join(proj, "_shared", "x.ts"), `export * from 'https://deno.land/std/http/server.ts'`)
	must(filepath.Join(proj, "other", "y.ts"), `import "https://deno.land/std@0.100.0/http/server.ts"`) // another function: not scanned
	must(filepath.Join(fn, "notes.md"), `https://deno.land/std@0.1.0/http/server.ts`)                   // not code
	got := stdServeURLs(proj, fn)
	want := []string{"https://deno.land/std/http/server.ts", "https://deno.land/std@0.168.0/http/server.ts"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if u := stdServeURLs(proj, filepath.Join(proj, "other")); len(u) != 2 { // own file + _shared
		t.Fatalf("other: %v", u)
	}
}

func TestWriteShimImportMapMergesBase(t *testing.T) {
	run, proj := t.TempDir(), t.TempDir()
	base := filepath.Join(proj, "deno.json")
	os.WriteFile(base, []byte(`{"imports":{"lib/":"./lib/","zod":"npm:zod@3","https://deno.land/std@0.1.0/http/server.ts":"./mine.ts"}}`), 0o644)
	p, err := writeShimImportMap(run, "abcd", "f", base,
		[]string{"https://deno.land/std@0.1.0/http/server.ts", "https://deno.land/std@0.168.0/http/server.ts"}, "/run/fnd/"+stdShimName)
	if err != nil {
		t.Fatal(err)
	}
	var m struct{ Imports map[string]string }
	b, _ := os.ReadFile(p)
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m.Imports["lib/"] != "file://"+filepath.Join(proj, "lib")+"/" || m.Imports["zod"] != "npm:zod@3" {
		t.Fatalf("base not kept: %v", m.Imports)
	}
	if m.Imports["https://deno.land/std@0.168.0/http/server.ts"] != "file:///run/fnd/"+stdShimName {
		t.Fatalf("shim missing: %v", m.Imports)
	}
	if m.Imports["https://deno.land/std@0.1.0/http/server.ts"] != "file://"+filepath.Join(proj, "mine.ts") {
		t.Fatalf("own mapping must win: %v", m.Imports)
	}
	os.WriteFile(base, []byte("{ // comment\n}"), 0o644)
	if _, err := writeShimImportMap(run, "abcd", "f", base, []string{"x"}, "/s"); err == nil {
		t.Fatal("jsonc must be refused, not mangled")
	}
}
