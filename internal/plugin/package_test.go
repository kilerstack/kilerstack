package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writePkg writes a minimal valid package and returns its directory.
func writePkg(t *testing.T, extra map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		ManifestFile: `schema: 1
id: demo
name: Demo
version: 1.0.0
summary: A demo.
functions:
  - { slug: api }
health: test/health.sql
`,
		"README.md":              "# demo\n",
		"sql/001_init.sql":       "create table t (id int);\n",
		"sql/002_more.sql":       "create table u (id int);\n",
		"sql/uninstall.sql":      "drop table t;\n",
		"functions/api/index.ts": "Deno.serve(() => new Response('ok'))\n",
		"test/health.sql":        "select true\n",
	}
	for k, v := range extra {
		files[k] = v
	}
	for name, body := range files {
		if body == "" {
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadPackage(t *testing.T) {
	p, ps := Load(writePkg(t, nil))
	if ps != nil {
		t.Fatal(ps)
	}
	if len(p.Migrations) != 2 || p.Migrations[0].File != "001_init.sql" || p.Uninstall == "" || p.HealthSQL == "" || p.FuncDirs["api"] == "" {
		t.Fatalf("%+v", p)
	}
	if len(p.Migrations[0].Checksum) != 64 {
		t.Fatal("checksum")
	}
}

func TestLoadPackageProblems(t *testing.T) {
	cases := []struct {
		name  string
		extra map[string]string
		file  string
		msg   string
	}{
		{"missing function dir", map[string]string{"functions/api/index.ts": "", "functions/api/x.txt": "x"}, ManifestFile, "index.ts"},
		{"unlisted function", map[string]string{"functions/other/index.ts": "x"}, "functions/other", "not in the functions list"},
		{"shared code", map[string]string{"functions/_shared/x.ts": "x"}, "functions/_shared", "not supported"},
		{"bad migration name", map[string]string{"sql/a b.sql": "x"}, "sql/a b.sql", "migration name"},
		{"nested sql", map[string]string{"sql/x/1.sql": "x"}, "sql/x/1.sql", "no subdirectories"},
		{"missing health", map[string]string{"test/health.sql": ""}, ManifestFile, "not in the package"},
		{"missing readme", map[string]string{"README.md": ""}, "README.md", "missing"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, ps := Load(writePkg(t, c.extra))
			for _, p := range ps {
				if p.File == c.file && strings.Contains(p.Msg, c.msg) {
					return
				}
			}
			t.Fatalf("want %s %q, got %v", c.file, c.msg, ps)
		})
	}
}

func TestPackageLimits(t *testing.T) {
	// 200 files is the limit.
	many := map[string]string{}
	for i := 0; i < MaxPackageFiles; i++ {
		many[filepath.Join("assets", strings.Repeat("a", 1+i%5)+string(rune('a'+i%26))+itoa3(i))] = "x"
	}
	if _, ps := Load(writePkg(t, many)); ps == nil || !strings.Contains(ps.Error(), "more than 200 files") {
		t.Fatalf("files: %v", ps)
	}
	// 5 MB is the limit.
	big := make([]byte, MaxPackageBytes)
	_, _ = rand.Read(big)
	if _, ps := Load(writePkg(t, map[string]string{"blob.bin": string(big)})); ps == nil || !strings.Contains(ps.Error(), "larger than 5 MB") {
		t.Fatalf("size: %v", ps)
	}
	// Links are refused.
	dir := writePkg(t, nil)
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "functions", "api", "passwd")); err != nil {
		t.Skip(err)
	}
	if _, ps := Load(dir); ps == nil || !strings.Contains(ps.Error(), "is a link") {
		t.Fatalf("symlink: %v", ps)
	}
	var buf bytes.Buffer
	if err := Pack(dir, &buf); err == nil || !strings.Contains(err.Error(), "is a link") {
		t.Fatalf("pack symlink: %v", err)
	}
}

func itoa3(i int) string {
	return string(rune('0'+i/100)) + string(rune('0'+i/10%10)) + string(rune('0'+i%10))
}

type tarEntry struct {
	name string
	typ  byte
	body string
	link string
}

func tarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Size: int64(len(e.body)), Linkname: e.link}
		if e.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			_, _ = tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestExtractTarGz(t *testing.T) {
	// Round trip through Pack, packed under a top directory.
	src := writePkg(t, nil)
	var buf bytes.Buffer
	if err := Pack(src, &buf); err != nil {
		t.Fatal(err)
	}
	root, err := ExtractTarGz(&buf, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, ps := Load(root); ps != nil {
		t.Fatal(ps)
	}
	nested := tarGz(t, []tarEntry{{name: "demo/", typ: tar.TypeDir}, {name: "demo/" + ManifestFile, typ: tar.TypeReg, body: "x"},
		{name: "demo/.git/config", typ: tar.TypeReg, body: "x"}})
	root, err = ExtractTarGz(bytes.NewReader(nested), t.TempDir())
	if err != nil || filepath.Base(root) != "demo" {
		t.Fatalf("top dir: %v %v", root, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		t.Fatal("dotfiles are skipped")
	}

	bad := []struct {
		name    string
		entries []tarEntry
		msg     string
	}{
		{"traversal", []tarEntry{{name: "../evil", typ: tar.TypeReg, body: "x"}}, "unsafe path"},
		{"absolute", []tarEntry{{name: "/etc/x", typ: tar.TypeReg, body: "x"}}, "unsafe path"},
		{"symlink", []tarEntry{{name: "x", typ: tar.TypeSymlink, link: "/etc/passwd"}}, "is a link"},
		{"hardlink", []tarEntry{{name: "x", typ: tar.TypeLink, link: "y"}}, "is a link"},
		{"device", []tarEntry{{name: "x", typ: tar.TypeChar}}, "unsupported"},
		{"no manifest", []tarEntry{{name: "README.md", typ: tar.TypeReg, body: "x"}}, "missing at the top"},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			_, err := ExtractTarGz(bytes.NewReader(tarGz(t, c.entries)), t.TempDir())
			if err == nil || !strings.Contains(err.Error(), c.msg) {
				t.Fatalf("want %q, got %v", c.msg, err)
			}
		})
	}
	var many []tarEntry
	for i := 0; i <= MaxPackageFiles; i++ {
		many = append(many, tarEntry{name: "f" + itoa3(i), typ: tar.TypeReg, body: "x"})
	}
	if _, err := ExtractTarGz(bytes.NewReader(tarGz(t, many)), t.TempDir()); err == nil || !strings.Contains(err.Error(), "more than 200") {
		t.Fatalf("file count: %v", err)
	}
	if _, err := ExtractTarGz(strings.NewReader("not gzip"), t.TempDir()); err == nil {
		t.Fatal("not gzip")
	}
}
