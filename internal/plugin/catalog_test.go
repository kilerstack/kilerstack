package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kilerstack/kilerstack/plugins"
)

// TestCatalogIndexFresh fails when plugins/index.json does not match the
// plugin directories (run kilerstack plugin index plugins), on disk and in
// the embedded copy.
func TestCatalogIndexFresh(t *testing.T) {
	disk := filepath.Join("..", "..", "plugins")
	want, err := os.ReadFile(filepath.Join(disk, IndexFile))
	if err != nil {
		t.Fatal(err)
	}
	for name, fsys := range map[string]fs.FS{"disk": os.DirFS(disk), "embedded": plugins.FS} {
		entries, err := BuildIndex(fsys)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := MarshalIndex(entries); !bytes.Equal(got, want) {
			t.Errorf("%s: plugins/index.json is out of date; run: go run ./cmd/kilerstack plugin index plugins\n got:\n%s\nwant:\n%s", name, got, want)
		}
	}
	if _, err := parseIndex(want); err != nil {
		t.Fatal(err)
	}
}

func TestPackDeterministic(t *testing.T) {
	dir := writePkg(t, nil)
	var a, b bytes.Buffer
	if err := Pack(dir, &a); err != nil {
		t.Fatal(err)
	}
	// Other times and modes on disk give the same bytes.
	old := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, _ error) error {
		_ = os.Chtimes(p, old, old)
		if !d.IsDir() {
			_ = os.Chmod(p, 0o600)
		}
		return nil
	})
	if err := Pack(dir, &b); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("Pack is not deterministic")
	}
	var c bytes.Buffer
	if err := PackFS(os.DirFS(dir), &c); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Bytes(), c.Bytes()) {
		t.Fatal("PackFS and Pack differ")
	}
	// The archive unpacks to a valid package.
	if _, err := lintArchive(a.Bytes()); err != nil {
		t.Fatal(err)
	}
}

// catalogDir writes a catalog directory with one plugin and its index.
func catalogDir(t *testing.T) (string, IndexEntry) {
	t.Helper()
	root := t.TempDir()
	pkg := writePkg(t, nil)
	if err := copyTree(pkg, filepath.Join(root, "demo")); err != nil {
		t.Fatal(err)
	}
	entries, err := BuildIndex(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].ID != "demo" || entries[0].Version != "1.0.0" || entries[0].Size == 0 {
		t.Fatalf("%+v", entries)
	}
	if err := os.WriteFile(filepath.Join(root, IndexFile), MarshalIndex(entries), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, entries[0]
}

func TestCatalogEmbedded(t *testing.T) {
	c := newCatalog("", "")
	list, infos := c.list(context.Background())
	if len(infos) != 1 || infos[0].Kind != SourceBuiltin || infos[0].Error != "" {
		t.Fatalf("%+v", infos)
	}
	want, _ := parseIndex(mustRead(t, filepath.Join("..", "..", "plugins", IndexFile)))
	if len(list) != len(want) {
		t.Fatalf("embedded catalog has %d entries, index.json %d", len(list), len(want))
	}
	if _, err := c.find(context.Background(), "no-such-plugin", ""); err == nil || !strings.Contains(err.Error(), "not in the catalog") {
		t.Fatalf("find: %v", err)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCatalogDirOverride(t *testing.T) {
	root, e := catalogDir(t)
	c := newCatalog(root, "")
	list, infos := c.list(context.Background())
	if len(list) != 1 || list[0].Source != SourceDir || infos[0].Kind != SourceDir || infos[0].Where != root {
		t.Fatalf("%+v %+v", list, infos)
	}
	hit, err := c.find(context.Background(), "demo", "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.archive(context.Background(), hit)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != e.SHA256 {
		t.Fatal("hash")
	}
	if _, err := c.find(context.Background(), "demo", "9.9.9"); err == nil {
		t.Fatal("unknown version must not be found")
	}
	// A changed file after the index was written is refused.
	if err := os.WriteFile(filepath.Join(root, "demo", "README.md"), []byte("# changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.archive(context.Background(), hit); err == nil || !strings.Contains(err.Error(), "index.json is out of date") {
		t.Fatalf("stale index: %v", err)
	}
}

// remoteCatalog serves index.json and the package of a catalog directory.
func remoteCatalog(t *testing.T, edit func(index []byte, pkg []byte) ([]byte, []byte)) (*httptest.Server, IndexEntry) {
	t.Helper()
	root, e := catalogDir(t)
	var pkg bytes.Buffer
	if err := Pack(filepath.Join(root, "demo"), &pkg); err != nil {
		t.Fatal(err)
	}
	index, body := mustRead(t, filepath.Join(root, IndexFile)), pkg.Bytes()
	if edit != nil {
		index, body = edit(index, body)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cat/index.json":
			w.Write(index)
		case "/cat/demo-1.0.0.tar.gz":
			w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, e
}

func TestCatalogURL(t *testing.T) {
	srv, _ := remoteCatalog(t, nil)
	c := newCatalog(t.TempDir(), srv.URL+"/cat/index.json")
	list, infos := c.list(context.Background())
	if len(infos) != 2 || infos[1].Kind != SourceURL || infos[1].Error != "" || len(list) != 1 || list[0].Source != SourceURL {
		t.Fatalf("%+v %+v", list, infos)
	}
	hit, err := c.find(context.Background(), "demo", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.archive(context.Background(), hit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lintArchive(b); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogURLHashMismatch(t *testing.T) {
	srv, _ := remoteCatalog(t, func(index, pkg []byte) ([]byte, []byte) {
		// Same size, other bytes: only the hash can catch it.
		evil := append([]byte(nil), pkg...)
		evil[len(evil)-1] ^= 0xff
		return index, evil
	})
	c := newCatalog(t.TempDir(), srv.URL+"/cat/index.json")
	hit, err := c.find(context.Background(), "demo", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.archive(context.Background(), hit)
	var ue *userError
	if !errors.As(err, &ue) || !strings.Contains(ue.msg, "does not match its SHA-256") || !strings.Contains(ue.msg, "nothing was installed") {
		t.Fatalf("hash mismatch must be refused: %v", err)
	}
}

func TestCatalogURLLimits(t *testing.T) {
	// A package larger than the limit is refused before it is read to the end.
	srv, _ := remoteCatalog(t, func(index, pkg []byte) ([]byte, []byte) {
		return index, make([]byte, MaxPackageBytes+10)
	})
	c := newCatalog(t.TempDir(), srv.URL+"/cat/index.json")
	hit, err := c.find(context.Background(), "demo", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.archive(context.Background(), hit); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("size limit: %v", err)
	}
	// An index larger than 1 MB is refused; the local catalog still lists.
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(bytes.Repeat([]byte(" "), maxIndexBytes+1))
	}))
	defer big.Close()
	c = newCatalog(t.TempDir(), big.URL+"/index.json")
	_, infos := c.list(context.Background())
	if len(infos) != 2 || !strings.Contains(infos[1].Error, "larger than") {
		t.Fatalf("%+v", infos)
	}
	// A bad entry in the index is refused.
	if _, err := parseIndex([]byte(`[{"id":"x","version":"1.0.0","sha256":"00","size":1}]`)); err == nil {
		t.Fatal("bad entry accepted")
	}
}

func TestCatalogLatest(t *testing.T) {
	e := func(id, v, src string) CatalogEntry {
		return CatalogEntry{IndexEntry: IndexEntry{ID: id, Version: v}, Source: src}
	}
	out := latest([]CatalogEntry{e("b", "1.0.0", SourceBuiltin), e("a", "1.0.0", SourceBuiltin), e("a", "1.2.0", SourceURL),
		e("b", "1.0.0", SourceURL)})
	if len(out) != 2 || out[0].ID != "a" || out[0].Version != "1.2.0" || out[1].Source != SourceBuiltin {
		t.Fatalf("%+v", out)
	}
}

func TestCheckStatementAndCells(t *testing.T) {
	for _, ok := range []string{"select 1", "  -- c\n with x as (select 1) select * from x", "values (1)", "table plugin_x.t"} {
		if _, err := checkStatement(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"select 1; select 2", "insert into t values (1)", "commit", "set role postgres", "copy t to stdout", ""} {
		if _, err := checkStatement(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
	if v, _ := cellValue(int64(5)); v != int64(5) {
		t.Error("int")
	}
	if v, _ := cellValue([16]byte{1}); v != "01000000-0000-0000-0000-000000000000" {
		t.Errorf("uuid %v", v)
	}
	long := strings.Repeat("é", maxCellChars+10)
	if v, _ := cellValue(long); len([]rune(v.(string))) != maxCellChars+1 {
		t.Error("cut")
	}
	if v, _ := cellValue(map[string]any{"a": 1}); v != `{"a":1}` {
		t.Errorf("json %v", v)
	}
}
