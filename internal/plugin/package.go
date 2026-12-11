package plugin

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Package limits (docs/plugins.md, "Package layout").
const (
	MaxPackageBytes = 5 << 20 // all files together, and the compressed upload
	MaxPackageFiles = 200
)

// migrationRe is the name of a migration file in sql/.
var migrationRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z_.-]{0,99}\.sql$`)

// entrypoints make a directory under functions/ a function.
var entrypoints = []string{"index.ts", "index.tsx", "index.js", "index.jsx", "index.mjs"}

// PackageError is a problem with an uploaded package (HTTP 400).
type PackageError struct{ Msg string }

func (e *PackageError) Error() string { return e.Msg }

func pkgErr(format string, a ...any) error { return &PackageError{Msg: fmt.Sprintf(format, a...)} }

// Migration is one SQL file of sql/.
type Migration struct {
	File     string `json:"file"`
	Checksum string `json:"checksum"`
	SQL      string `json:"-"`
}

// Package is a plugin directory that has been read and linted.
type Package struct {
	Dir        string
	Manifest   *Manifest
	Migrations []Migration // name order
	Uninstall  string      // sql/uninstall.sql, may be empty
	HealthSQL  string
	FuncDirs   map[string]string // slug -> directory
}

// ExtractTarGz unpacks a plugin .tar.gz into dst (it must exist and be
// empty) and returns the package root: dst, or the one top directory that
// holds the manifest. Links, devices, absolute paths and ".." are refused.
// Dotfiles are skipped.
func ExtractTarGz(r io.Reader, dst string) (string, error) {
	gz, err := gzip.NewReader(io.LimitReader(r, MaxPackageBytes+1))
	if err != nil {
		return "", pkgErr("the package is not a gzip stream: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	files := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if strings.Contains(err.Error(), "unexpected EOF") {
				return "", pkgErr("the package is larger than %d MB or cut short", MaxPackageBytes>>20)
			}
			return "", pkgErr("bad tar archive: %v", err)
		}
		rel, skip, err := cleanEntry(h.Name)
		if err != nil {
			return "", err
		}
		if skip {
			continue
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", err
			}
		case tar.TypeReg:
			if files++; files > MaxPackageFiles {
				return "", pkgErr("the package has more than %d files", MaxPackageFiles)
			}
			if total += h.Size; total > MaxPackageBytes {
				return "", pkgErr("the package is larger than %d MB", MaxPackageBytes>>20)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				return "", pkgErr("%s: duplicate or conflicting entry", rel)
			}
			n, err := io.Copy(f, io.LimitReader(tr, h.Size))
			cerr := f.Close()
			if err != nil || cerr != nil || n != h.Size {
				return "", pkgErr("%s: cannot read it from the archive", rel)
			}
		case tar.TypeXGlobalHeader, tar.TypeXHeader:
		case tar.TypeSymlink, tar.TypeLink:
			return "", pkgErr("%s is a link; links are not allowed in a plugin package", rel)
		default:
			return "", pkgErr("%s has an unsupported entry type", rel)
		}
	}
	return findRoot(dst)
}

// cleanEntry turns a tar name into a safe relative path. skip is true for the
// root and for dotfiles.
func cleanEntry(name string) (rel string, skip bool, err error) {
	n := strings.TrimPrefix(strings.ReplaceAll(name, "\\", "/"), "./")
	n = strings.TrimSuffix(n, "/")
	if n == "" || n == "." {
		return "", true, nil
	}
	if strings.HasPrefix(n, "/") || strings.ContainsRune(n, 0) {
		return "", false, pkgErr("unsafe path %q in the package", name)
	}
	for _, part := range strings.Split(n, "/") {
		if part == ".." {
			return "", false, pkgErr("unsafe path %q in the package", name)
		}
		if strings.HasPrefix(part, ".") {
			return "", true, nil
		}
	}
	return path.Clean(n), false, nil
}

// findRoot returns dir when it holds the manifest, or its only subdirectory
// when that one does.
func findRoot(dir string) (string, error) {
	if _, err := os.Stat(filepath.Join(dir, ManifestFile)); err == nil {
		return dir, nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	if len(ents) == 1 && ents[0].IsDir() {
		sub := filepath.Join(dir, ents[0].Name())
		if _, err := os.Stat(filepath.Join(sub, ManifestFile)); err == nil {
			return sub, nil
		}
	}
	return "", pkgErr("%s is missing at the top of the package", ManifestFile)
}

// walkPackage lists the regular files of a package directory (slash paths,
// sorted). It refuses links and enforces the limits. Dotfiles are skipped.
func walkPackage(dir string) ([]string, error) {
	var out []string
	var total int64
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			return pkgErr("%s is a link; links are not allowed in a plugin package", rel)
		case info.IsDir():
			return nil
		case !info.Mode().IsRegular():
			return pkgErr("%s is not a regular file", rel)
		}
		if len(out)+1 > MaxPackageFiles {
			return pkgErr("the package has more than %d files", MaxPackageFiles)
		}
		if total += info.Size(); total > MaxPackageBytes {
			return pkgErr("the package is larger than %d MB", MaxPackageBytes>>20)
		}
		out = append(out, rel)
		return nil
	})
	sort.Strings(out)
	return out, err
}

// Load reads and lints a package directory. It needs no server. The
// returned problems name the file and the key; with problems the package is nil.
func Load(dir string) (*Package, Problems) {
	files, err := walkPackage(dir)
	if err != nil {
		return nil, Problems{{File: filepath.Base(dir), Msg: err.Error()}}
	}
	data, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return nil, Problems{{File: ManifestFile, Msg: "missing: every package needs it at the top"}}
	}
	m, ps := ParseManifest(data)
	if ps != nil {
		return nil, ps
	}
	ps = m.Validate()
	p := &Package{Dir: dir, Manifest: m, FuncDirs: map[string]string{}}
	have := map[string]bool{}
	for _, f := range files {
		have[f] = true
	}
	if !have["README.md"] {
		ps = append(ps, Problem{File: "README.md", Msg: "missing: document what the plugin does and its client API"})
	}
	ps = append(ps, p.loadSQL(files)...)
	ps = append(ps, p.loadFunctions(files)...)
	if m.Health != "" && safeRelPath(m.Health) {
		if b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(m.Health))); err != nil || !have[m.Health] {
			ps = append(ps, Problem{File: ManifestFile, Key: "health", Msg: m.Health + " is not in the package"})
		} else if strings.TrimSpace(string(b)) == "" {
			ps = append(ps, Problem{File: m.Health, Msg: "the health check is empty"})
		} else {
			p.HealthSQL = string(b)
		}
	}
	if len(ps) > 0 {
		return nil, ps
	}
	return p, nil
}

func (p *Package) loadSQL(files []string) Problems {
	var ps Problems
	for _, f := range files {
		name, ok := strings.CutPrefix(f, "sql/")
		if !ok {
			continue
		}
		if strings.Contains(name, "/") {
			ps = append(ps, Problem{File: f, Msg: "sql/ holds files only, no subdirectories"})
			continue
		}
		if !migrationRe.MatchString(name) {
			ps = append(ps, Problem{File: f, Msg: "a migration name is [0-9A-Za-z][0-9A-Za-z_.-]*.sql"})
			continue
		}
		b, err := os.ReadFile(filepath.Join(p.Dir, "sql", name))
		if err != nil {
			ps = append(ps, Problem{File: f, Msg: err.Error()})
			continue
		}
		if name == "uninstall.sql" {
			p.Uninstall = string(b)
			continue
		}
		p.Migrations = append(p.Migrations, Migration{File: name, Checksum: checksum(b), SQL: string(b)})
	}
	sort.Slice(p.Migrations, func(i, j int) bool { return p.Migrations[i].File < p.Migrations[j].File })
	return ps
}

func (p *Package) loadFunctions(files []string) Problems {
	var ps Problems
	dirs := map[string]bool{}
	for _, f := range files {
		rest, ok := strings.CutPrefix(f, "functions/")
		if !ok {
			continue
		}
		d, _, nested := strings.Cut(rest, "/")
		if !nested {
			ps = append(ps, Problem{File: f, Msg: "functions/ holds one directory per function"})
			continue
		}
		dirs[d] = true
	}
	for d := range dirs {
		if d == "_shared" {
			ps = append(ps, Problem{File: "functions/_shared", Msg: "shared code is not supported in version 1: keep each function directory self-contained"})
			continue
		}
		listed := false
		for _, f := range p.Manifest.Functions {
			listed = listed || f.Slug == d
		}
		if !listed {
			ps = append(ps, Problem{File: "functions/" + d, Msg: "this directory is not in the functions list of the manifest"})
		}
	}
	for i, f := range p.Manifest.Functions {
		dir := filepath.Join(p.Dir, "functions", f.Slug)
		if !hasEntrypoint(dir) {
			ps = append(ps, Problem{File: ManifestFile, Key: fmt.Sprintf("functions[%d].slug", i),
				Msg: "functions/" + f.Slug + "/index.ts (or .js, .mjs, .tsx, .jsx) is missing"})
			continue
		}
		p.FuncDirs[f.Slug] = dir
	}
	return ps
}

func hasEntrypoint(dir string) bool {
	for _, e := range entrypoints {
		if st, err := os.Lstat(filepath.Join(dir, e)); err == nil && st.Mode().IsRegular() {
			return true
		}
	}
	return false
}

func checksum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Pack writes a package directory as tar.gz (for the CLI). It refuses what
// the server would refuse. The archive is deterministic: sorted entries,
// fixed times, modes and owners, so its SHA-256 is reproducible.
func Pack(dir string, w io.Writer) error {
	files, err := walkPackage(dir)
	if err != nil {
		return err
	}
	return packFiles(files, func(rel string) ([]byte, error) {
		return os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	}, w)
}

// PackFS is Pack for a package in a file system (the embedded catalog).
func PackFS(fsys fs.FS, w io.Writer) error {
	files, err := walkFS(fsys)
	if err != nil {
		return err
	}
	return packFiles(files, func(rel string) ([]byte, error) { return fs.ReadFile(fsys, rel) }, w)
}

func packFiles(files []string, read func(string) ([]byte, error), w io.Writer) error {
	gz, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	for _, rel := range files {
		b, err := read(rel)
		if err != nil {
			return err
		}
		h := &tar.Header{Name: rel, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0),
			Format: tar.FormatPAX}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := tw.Write(b); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// walkFS is walkPackage for a file system.
func walkFS(fsys fs.FS) ([]string, error) {
	var out []string
	var total int64
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			return pkgErr("%s is a link; links are not allowed in a plugin package", p)
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			return pkgErr("%s is not a regular file", p)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if len(out)+1 > MaxPackageFiles {
			return pkgErr("the package has more than %d files", MaxPackageFiles)
		}
		if total += info.Size(); total > MaxPackageBytes {
			return pkgErr("the package is larger than %d MB", MaxPackageBytes>>20)
		}
		out = append(out, p)
		return nil
	})
	sort.Strings(out)
	return out, err
}

// copyTree copies a package directory (regular files only) to dst.
func copyTree(src, dst string) error {
	files, err := walkPackage(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, rel := range files {
		b, err := os.ReadFile(filepath.Join(src, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		t := filepath.Join(dst, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(t), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(t, b, 0o644); err != nil {
			return err
		}
	}
	return nil
}
