package functions

import (
	"os"
	"path/filepath"
	"testing"
)

// The functions runtime runs as another user than kilerstack, so every deployed
// directory must be readable, also the one that MkdirTemp makes with 0700.
func TestCopyDirIsReadableByOthers(t *testing.T) {
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "stage")
	if err := os.MkdirAll(filepath.Join(src, "lib"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "lib", "a.ts"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := copyDir(src, dst); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]os.FileMode{".": 0o755, "lib": 0o755, "lib/a.ts": 0o644} {
		fi, err := os.Stat(filepath.Join(dst, p))
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s: mode %o, want %o", p, got, want)
		}
	}
}
