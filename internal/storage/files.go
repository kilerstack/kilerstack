package storage

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/kilerstack/kilerstack/internal/project"
)

const tmpDirName = ".tmp"

var (
	uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	// A bucket id is also a directory name: it starts with a letter, digit or
	// underscore, so it can be neither "." nor ".." nor the ".tmp" directory.
	bucketRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_ .\-]{0,99}$`)
)

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func validBucketID(id string) *apiError {
	if !bucketRe.MatchString(id) {
		return badRequest("Invalid bucket name: use 1-100 characters from letters, digits, space, _ - and .")
	}
	return nil
}

// validObjectName checks an object key. It is the same rule set Supabase
// applies in spirit: no empty or dot segments, no control characters.
// The name only lives in the database; file names are server-made UUIDs.
func validObjectName(name string) *apiError {
	if name == "" || len(name) > 1024 {
		return badRequest("Invalid object name: use 1-1024 bytes")
	}
	if !utf8.ValidString(name) {
		return badRequest("Invalid object name: not valid UTF-8")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return badRequest("Invalid object name: control characters are not allowed")
		}
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return badRequest("Invalid object name: empty, '.' and '..' path segments are not allowed")
		}
	}
	return nil
}

// ---- disk layer ----

// bucketDir is <root>/<ref>/<bucket>. ref and bucket are checked, so the
// result always stays inside root.
func (s *Service) bucketDir(ref, bucket string) (string, error) {
	if !project.ValidRef(ref) {
		return "", errors.New("storage: bad project ref")
	}
	if validBucketID(bucket) != nil {
		return "", errors.New("storage: bad bucket id")
	}
	return filepath.Join(s.root, ref, bucket), nil
}

// filePath is the file of one object version.
func (s *Service) filePath(ref, bucket, version string) (string, error) {
	if !uuidRe.MatchString(version) {
		return "", errors.New("storage: bad version")
	}
	dir, err := s.bucketDir(ref, bucket)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, version), nil
}

// newTemp creates a temp file for an upload on the same file system as the
// final location, so the rename is atomic.
func (s *Service) newTemp(ref string) (*os.File, error) {
	if !project.ValidRef(ref) {
		return nil, errors.New("storage: bad project ref")
	}
	dir := filepath.Join(s.root, ref, tmpDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.CreateTemp(dir, "up-*")
}

// place moves a finished temp file to the final path of a version.
func (s *Service) place(tmp, ref, bucket, version string) (string, error) {
	dst, err := s.filePath(ref, bucket, version)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return "", err
	}
	return dst, nil
}

// removeVersion deletes one version file. A missing file is fine.
func (s *Service) removeVersion(ref, bucket string, version *string) {
	if version == nil {
		return
	}
	path, err := s.filePath(ref, bucket, *version)
	if err != nil {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.app.Log.Warn("storage: cannot remove file", "ref", ref, "bucket", bucket, "err", err)
	}
}

// linkOrCopy makes a new version file from an existing one. Version files
// are never changed after they are written, so a hard link is safe.
func (s *Service) linkOrCopy(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

// ---- mime helpers ----

// mimeAllowed reports whether a content type passes the allowed_mime_types
// list of a bucket. Entries are "type/subtype" or "type/*".
func mimeAllowed(allowed []string, contentType string) bool {
	if len(allowed) == 0 {
		return true
	}
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	for _, a := range allowed {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == ct || a == "*/*" || a == "*" {
			return true
		}
		if pre, ok := strings.CutSuffix(a, "/*"); ok && strings.HasPrefix(ct, pre+"/") {
			return true
		}
	}
	return false
}

// riskyType reports types a browser would run as a page (HTML, SVG, XML).
func riskyType(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	switch ct {
	case "text/html", "application/xhtml+xml", "image/svg+xml", "text/xml", "application/xml", "text/xsl":
		return true
	}
	return false
}

func dirOf(p string) string { return filepath.Dir(p) }

// removeEmptyDir removes a directory only when it is empty.
func removeEmptyDir(dir string) error { return os.Remove(dir) }

var errTooLarge = newErr(http.StatusRequestEntityTooLarge, "Payload too large", "The object exceeded the maximum allowed size")
