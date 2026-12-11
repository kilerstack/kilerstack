package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCatalogSpec(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Mkdir(filepath.Join(dir, "app-config"), 0o700); err != nil {
		t.Fatal(err)
	}
	for arg, want := range map[string]bool{
		"fcm-push": true, "fcm-push@1.0.0": true, "app-config": false, // a directory of that name wins
		"./fcm-push": false, "fcm-push.tar.gz": false, "fcm-push@latest": false, "Fcm": false, "": false,
	} {
		if got := catalogSpec(arg); got != want {
			t.Errorf("%q: got %v, want %v", arg, got, want)
		}
	}
}
