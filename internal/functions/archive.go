package functions

import (
	"archive/tar"
	"compress/gzip"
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
)

// Upload limits. A functions tree is source code: these are generous.
const (
	MaxArchiveBytes   = 64 << 20  // compressed upload
	maxExtractedBytes = 256 << 20 // all files together
	maxFileBytes      = 64 << 20
	maxEntries        = 20000
)

var slugRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,62}$`)

// Names that cannot be function slugs: they are admin API path words.
var reservedSlugs = map[string]bool{"secrets": true, "logs": true}

// entrypoints are the file names that make a directory a function.
var entrypoints = []string{"index.ts", "index.tsx", "index.js", "index.jsx", "index.mjs"}

// ValidSlug reports whether s can be a function slug.
func ValidSlug(s string) bool { return slugRe.MatchString(s) && !reservedSlugs[strings.ToLower(s)] }

// ArchiveError is a problem with the uploaded archive (HTTP 400).
type ArchiveError struct{ Msg string }

func (e *ArchiveError) Error() string { return e.Msg }

func bad(format string, a ...any) error { return &ArchiveError{Msg: fmt.Sprintf(format, a...)} }

// Extract reads a tar.gz of a supabase/functions tree into dst (must exist and
// be empty). It refuses absolute paths, "..", links and device files, skips
// dotfiles (.git, .env, .DS_Store) and enforces size limits.
func Extract(r io.Reader, dst string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return bad("body is not a gzip stream: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	count := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return bad("bad tar archive: %v", err)
		}
		if count++; count > maxEntries {
			return bad("archive has more than %d entries", maxEntries)
		}
		rel, ok, err := cleanName(h.Name)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if h.Size > maxFileBytes {
				return bad("%s is larger than %d MB", rel, maxFileBytes>>20)
			}
			if total += h.Size; total > maxExtractedBytes {
				return bad("archive is larger than %d MB when extracted", maxExtractedBytes>>20)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				return bad("cannot create %s (duplicate or conflicting entry)", rel)
			}
			n, err := io.Copy(f, io.LimitReader(tr, h.Size))
			cerr := f.Close()
			if err != nil || cerr != nil || n != h.Size {
				return bad("cannot read %s from the archive", rel)
			}
		case tar.TypeXGlobalHeader, tar.TypeXHeader:
			// pax metadata, nothing to write
		case tar.TypeSymlink, tar.TypeLink:
			return bad("%s is a link; links are not allowed in a functions archive", rel)
		default:
			return bad("%s has an unsupported entry type", rel)
		}
	}
}

// cleanName turns a tar entry name into a safe relative slash path. ok is
// false for entries to skip (the root itself, dotfiles).
func cleanName(name string) (rel string, ok bool, err error) {
	n := strings.TrimPrefix(strings.ReplaceAll(name, "\\", "/"), "./")
	if n == "" || n == "." {
		return "", false, nil
	}
	if strings.HasPrefix(n, "/") || strings.ContainsRune(n, 0) {
		return "", false, bad("unsafe path %q", name)
	}
	n = strings.TrimSuffix(n, "/")
	for _, part := range strings.Split(n, "/") {
		if part == ".." || part == "." || part == "" {
			return "", false, bad("unsafe path %q", name)
		}
		if strings.HasPrefix(part, ".") {
			return "", false, nil // dotfiles are skipped
		}
	}
	return path.Clean(n), true, nil
}

// Layout describes an extracted tree.
type Layout struct {
	Root      string   // directory that holds the slug directories
	Functions []string // slugs, sorted
	Shared    []string // other top-level entries (_shared, import_map.json, ...), sorted
}

// Scan finds the functions in an extracted tree. A function is a top-level
// directory with an entrypoint (index.ts, ...). Directories that start with
// "_" and every other top-level entry are shared files. When the root has no
// function but holds a single "functions" or "supabase/functions" directory,
// that directory is the root (tar was run from the project root).
func Scan(dir string) (*Layout, error) {
	for _, sub := range []string{"", "functions", "supabase/functions"} {
		root := filepath.Join(dir, filepath.FromSlash(sub))
		l, err := scanRoot(root)
		if err != nil {
			if sub == "" {
				return nil, err
			}
			continue
		}
		if len(l.Functions) > 0 {
			return l, nil
		}
	}
	return nil, bad("no function found: each function is a directory with an index.ts at the top of the archive")
}

func scanRoot(root string) (*Layout, error) {
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	l := &Layout{Root: root}
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() && !strings.HasPrefix(name, "_") && hasEntrypoint(filepath.Join(root, name)) {
			if !ValidSlug(name) {
				return nil, bad("function name %q is not valid: use letters, digits, - and _, start with a letter, max 63 chars", name)
			}
			l.Functions = append(l.Functions, name)
			continue
		}
		l.Shared = append(l.Shared, name)
	}
	sort.Strings(l.Functions)
	sort.Strings(l.Shared)
	return l, nil
}

func hasEntrypoint(dir string) bool {
	for _, n := range entrypoints {
		if st, err := os.Stat(filepath.Join(dir, n)); err == nil && st.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// PackDir writes a tar.gz of a local supabase/functions directory to w. It
// skips dotfiles and links. The CLI uses it for `kilerstack functions deploy`.
func PackDir(dir string, w io.Writer) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil // symlinks and special files
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			h.Name += "/"
		}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}
