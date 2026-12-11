package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestTarGzExtraRoundTrip(t *testing.T) {
	src := filepath.Join(t.TempDir(), "functions", "oldref")
	if err := os.MkdirAll(filepath.Join(src, "hello"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "hello", "index.ts"), []byte("Deno.serve(() => new Response('hi'))"), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "x.functions.tar.gz")
	if _, err := tarGzExtra(context.Background(), src, dest, map[string][]byte{".meta.json": []byte(`{"a":1}`)}); err != nil {
		t.Fatal(err)
	}
	// Unpacked under another ref: the archive holds paths relative to the old directory.
	out := filepath.Join(t.TempDir(), "functions", "newref")
	if err := untarGzMode(dest, out, 0o755, 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(out, "hello", "index.ts"))
	if err != nil || string(b) != "Deno.serve(() => new Response('hi'))" {
		t.Fatalf("file: %q %v", b, err)
	}
	st, _ := os.Stat(filepath.Join(out, "hello", "index.ts"))
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v: the runtime reads the files as another user", st.Mode().Perm())
	}
	if m, err := os.ReadFile(filepath.Join(out, ".meta.json")); err != nil || string(m) != `{"a":1}` {
		t.Fatalf("extra file: %q %v", m, err)
	}
}

func TestBackupFiles(t *testing.T) {
	b := Backup{Path: "backups/r/1.dump"}
	if got := b.files(); len(got) != 1 {
		t.Fatalf("dump only: %v", got)
	}
	b.StoragePath, b.FunctionsPath = "backups/r/1.storage.tar.gz", "backups/r/1.functions.tar.gz"
	if got := b.files(); len(got) != 3 || got[2] != b.FunctionsPath {
		t.Fatalf("all parts: %v", got)
	}
}
