package functions

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kilerstack/kilerstack/internal/admin"
)

const (
	maxViewFileBytes = 512 << 10
	maxTreeEntries   = 2000
)

// FileEntry is one file of a function's source tree.
type FileEntry struct {
	Path   string    `json:"path"` // relative to the project functions dir, slash separated
	Size   int64     `json:"size"`
	Shared bool      `json:"shared"` // not inside <slug>/: shared code or import map
	MTime  time.Time `json:"mtime"`
}

// sourceFiles lists the files the panel shows for one function: its own
// directory plus the shared top-level entries (_shared/, deno.json, ...).
func (s *Service) sourceFiles(ref, slug string) ([]FileEntry, error) {
	root := s.projectDir(ref)
	var out []FileEntry
	walk := func(sub string, shared bool) error {
		base := filepath.Join(root, sub)
		return filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if strings.HasPrefix(d.Name(), ".") && p != base {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil || !info.Mode().IsRegular() {
				return nil // links and special files are never shown
			}
			if len(out) >= maxTreeEntries {
				return fs.SkipAll
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return nil
			}
			out = append(out, FileEntry{Path: filepath.ToSlash(rel), Size: info.Size(), Shared: shared, MTime: info.ModTime()})
			return nil
		})
	}
	if err := walk(slug, false); err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, ".") || n == slug || (e.IsDir() && !strings.HasPrefix(n, "_")) {
			continue // another function, or a dotfile
		}
		if e.IsDir() {
			if err := walk(n, true); err != nil {
				return nil, err
			}
		} else if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			out = append(out, FileEntry{Path: n, Size: info.Size(), Shared: true, MTime: info.ModTime()})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Shared != out[j].Shared {
			return !out[i].Shared
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

// allowedSource reports whether rel is a file the panel may show for slug.
func allowedSource(rel, slug string) bool {
	if rel == "" || strings.ContainsAny(rel, "\\\x00") || strings.HasPrefix(rel, "/") {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	first, rest, hasRest := strings.Cut(rel, "/")
	switch {
	case first == slug:
		return hasRest && rest != ""
	case strings.HasPrefix(first, "_"):
		return hasRest
	default:
		return !hasRest // a top-level file such as deno.json
	}
}

func (s *Service) apiFiles(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	slug := r.PathValue("slug")
	f, err := s.lookup(r.Context(), p.Ref, slug)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if f == nil {
		admin.WriteError(w, http.StatusNotFound, "function not found")
		return
	}
	files, err := s.sourceFiles(p.Ref, slug)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if files == nil {
		files = []FileEntry{}
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"files": files})
}

// GET .../file?path=<rel>: the text of one source file (max 512 KB).
func (s *Service) apiFile(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	slug := r.PathValue("slug")
	rel := r.URL.Query().Get("path")
	if !slugRe.MatchString(slug) || !allowedSource(rel, slug) {
		admin.WriteError(w, http.StatusBadRequest, "bad file path")
		return
	}
	full := filepath.Join(s.projectDir(p.Ref), filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() {
		admin.WriteError(w, http.StatusNotFound, "file not found")
		return
	}
	// Refuse a path that goes through a symlinked directory.
	if real, err := filepath.EvalSymlinks(full); err != nil || !strings.HasPrefix(real, evalDir(s.projectDir(p.Ref))+string(filepath.Separator)) {
		admin.WriteError(w, http.StatusNotFound, "file not found")
		return
	}
	fh, err := os.Open(full)
	if err != nil {
		admin.WriteError(w, http.StatusNotFound, "file not found")
		return
	}
	defer fh.Close()
	buf, err := io.ReadAll(io.LimitReader(fh, maxViewFileBytes+1))
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	trunc := len(buf) > maxViewFileBytes
	if trunc {
		buf = buf[:maxViewFileBytes]
		for len(buf) > 0 && !utf8.Valid(buf) {
			buf = buf[:len(buf)-1]
		}
	}
	binary := strings.ContainsRune(string(buf), 0) || !utf8.Valid(buf)
	out := map[string]any{"path": rel, "size": info.Size(), "truncated": trunc, "binary": binary, "mtime": info.ModTime()}
	if !binary {
		out["text"] = string(buf)
	}
	admin.WriteJSON(w, http.StatusOK, out)
}

func evalDir(d string) string {
	if r, err := filepath.EvalSymlinks(d); err == nil {
		return r
	}
	return d
}

// GET .../download?format=tar.gz|zip: the function and its shared files in
// the layout `deploy` reads, so the download can be deployed again.
func (s *Service) apiDownload(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	slug := r.PathValue("slug")
	f, err := s.lookup(r.Context(), p.Ref, slug)
	if err != nil || f == nil {
		admin.WriteError(w, http.StatusNotFound, "function not found")
		return
	}
	files, err := s.sourceFiles(p.Ref, slug)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	root := s.projectDir(p.Ref)
	open := func(e FileEntry) (*os.File, bool) {
		full := filepath.Join(root, filepath.FromSlash(e.Path))
		if real, err := filepath.EvalSymlinks(full); err != nil || !strings.HasPrefix(real, evalDir(root)+string(filepath.Separator)) {
			return nil, false
		}
		fh, err := os.Open(full)
		return fh, err == nil
	}
	if r.URL.Query().Get("format") == "zip" {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+slug+`.zip"`)
		zw := zip.NewWriter(w)
		for _, e := range files {
			fh, ok := open(e)
			if !ok {
				continue
			}
			wr, err := zw.CreateHeader(&zip.FileHeader{Name: e.Path, Method: zip.Deflate, Modified: e.MTime})
			if err == nil {
				_, _ = io.Copy(wr, fh)
			}
			fh.Close()
		}
		_ = zw.Close()
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+slug+`.tar.gz"`)
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, e := range files {
		fh, ok := open(e)
		if !ok {
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Name: e.Path, Typeflag: tar.TypeReg, Mode: 0o644, Size: e.Size, ModTime: e.MTime}); err == nil {
			_, _ = io.CopyN(tw, fh, e.Size)
		}
		fh.Close()
	}
	_ = tw.Close()
	_ = gz.Close()
}

// GET .../invocations: the newest requests, from the in-memory counter.
func (s *Service) apiInvocations(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	slug := r.PathValue("slug")
	if f, err := s.lookup(r.Context(), p.Ref, slug); err != nil || f == nil {
		admin.WriteError(w, http.StatusNotFound, "function not found")
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"invocations": s.metrics.recent(p.Ref, slug, 100), "counting_since": s.metrics.st.Since()})
}

// GET .../metrics
func (s *Service) apiMetrics(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	slug := r.PathValue("slug")
	f, err := s.lookup(r.Context(), p.Ref, slug)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if f == nil {
		admin.WriteError(w, http.StatusNotFound, "function not found")
		return
	}
	admin.WriteJSON(w, http.StatusOK, s.metrics.view(p.Ref, slug, r.URL.Query().Get("range")))
}
