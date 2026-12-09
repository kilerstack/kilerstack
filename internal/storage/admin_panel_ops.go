package storage

// Operations behind the panel screens (Files, Settings). The admin routes
// live in internal/admin/storage_panel.go (the admin package imports this
// one, so this package cannot register them itself).

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0150_storage_settings.sql
var settingsSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0150_storage_settings", Target: dbschema.Meta, SQL: settingsSQL})
	// The panel can change the global upload limit. The stored value wins
	// over KILERSTACK_STORAGE_FILE_SIZE_LIMIT. Load it when a project starts
	// (the meta migrations have run by then).
	project.OnProjectStart(func(ctx context.Context, m *project.Manager, _ *project.Project) error {
		sharedMu.Lock()
		s := shared
		sharedMu.Unlock()
		if s != nil {
			s.loadSettings(ctx, m)
		}
		return nil
	})
}

const settingFileLimit = "file_size_limit"

func (s *Service) limit() int64 { return s.fileLimit.Load() }

func (s *Service) loadSettings(ctx context.Context, m *project.Manager) {
	var v string
	err := m.Meta.QueryRow(ctx, `select value from storage_settings where key = $1`, settingFileLimit).Scan(&v)
	if err != nil {
		return
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
		s.fileLimit.Store(n)
	}
}

// MaxAllowedFileSize is the highest global limit the panel accepts (5 GB).
const MaxAllowedFileSize int64 = 5 << 30

// SetMaxFileSize stores a new global upload limit in bytes and applies it at
// once. A bucket limit above the new value keeps working: the lower one wins.
func (s *Service) SetMaxFileSize(ctx context.Context, n int64) error {
	if n < 1<<10 || n > MaxAllowedFileSize {
		return badRequest("The global file size limit must be between 1 KB and 5 GB")
	}
	_, err := s.app.Manager.Meta.Exec(ctx, `insert into storage_settings(key, value) values ($1, $2)
		on conflict (key) do update set value = excluded.value, updated_at = now()`, settingFileLimit, strconv.FormatInt(n, 10))
	if err != nil {
		return err
	}
	s.fileLimit.Store(n)
	return nil
}

// SignDownload makes a signed download path (/object/sign/<bucket>/<name>?token=...)
// for an existing object. The caller prefixes the project storage URL.
func (s *Service) SignDownload(ctx context.Context, p *project.Project, bucket, name string, ttl time.Duration) (string, error) {
	if ttl <= 0 || ttl > maxSignedTTL {
		return "", badRequest("Choose a validity between 1 second and " + maxSignedTTL.String())
	}
	if _, err := s.FindObject(ctx, p, ServiceActor(), bucket, name); err != nil {
		return "", err
	}
	tok, err := signToken(p, signedClaims{URL: bucket + "/" + name, Kind: kindDownload}, ttl)
	if err != nil {
		return "", err
	}
	return signedPath(bucket, name, tok), nil
}

// namesUnder lists object names below a folder prefix (the prefix ends with "/").
func (s *Service) namesUnder(ctx context.Context, p *project.Project, bucket, prefix string, limit int) ([]string, error) {
	var names []string
	err := s.withTx(ctx, p, nil, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select name from storage.objects where bucket_id = $1 and name like $2 order by name limit $3`,
			bucket, escapeLike(prefix)+"%", limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			names = append(names, n)
		}
		return rows.Err()
	})
	return names, err
}

// maxFolderOps caps how many objects one folder move or delete touches.
const maxFolderOps = 5000

func folderPrefix(s string) string { return strings.Trim(s, "/") + "/" }

// MoveFolder renames every object below srcPrefix so that it sits below
// dstPrefix, in the same or another bucket. It returns how many moved.
func (s *Service) MoveFolder(ctx context.Context, p *project.Project, srcBucket, srcPrefix, dstBucket, dstPrefix string) (int, error) {
	src, dst := folderPrefix(srcPrefix), folderPrefix(dstPrefix)
	if src == "/" || dst == "/" {
		return 0, badRequest("Folder names cannot be empty")
	}
	if srcBucket == dstBucket && strings.HasPrefix(dst, src) {
		return 0, badRequest("A folder cannot move into itself")
	}
	names, err := s.namesUnder(ctx, p, srcBucket, src, maxFolderOps+1)
	if err != nil {
		return 0, err
	}
	if len(names) > maxFolderOps {
		return 0, badRequest(fmt.Sprintf("The folder holds more than %d files. Move it in parts", maxFolderOps))
	}
	if len(names) == 0 {
		return 0, errObjectNotFound
	}
	moved := 0
	for _, n := range names {
		if err := s.Move(ctx, p, ServiceActor(), srcBucket, n, dstBucket, dst+strings.TrimPrefix(n, src)); err != nil {
			return moved, err
		}
		moved++
	}
	return moved, nil
}

// RemoveFolder deletes every object below a folder prefix.
func (s *Service) RemoveFolder(ctx context.Context, p *project.Project, bucket, prefix string) (int, error) {
	pre := folderPrefix(prefix)
	if pre == "/" {
		return 0, badRequest("Folder names cannot be empty")
	}
	total := 0
	for {
		names, err := s.namesUnder(ctx, p, bucket, pre, 500)
		if err != nil {
			return total, err
		}
		if len(names) == 0 {
			return total, nil
		}
		gone, err := s.Remove(ctx, p, ServiceActor(), bucket, names)
		if err != nil {
			return total, err
		}
		if len(gone) == 0 {
			return total, nil
		}
		total += len(gone)
	}
}

// ObjectHead is the first bytes of an object, for the text preview.
type ObjectHead struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Mimetype  string `json:"mimetype"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
	Binary    bool   `json:"binary"`

	CreatedAt *time.Time `json:"created_at"`
	UpdatedAt *time.Time `json:"updated_at"`
}

// ReadHead returns up to max bytes of an object as text. A file with a NUL
// byte or invalid UTF-8 at the start counts as binary and gives no text.
func (s *Service) ReadHead(ctx context.Context, p *project.Project, bucket, name string, max int) (*ObjectHead, error) {
	obj, f, err := s.OpenObject(ctx, p, ServiceActor(), bucket, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := obj.meta()
	h := &ObjectHead{Name: obj.Name, Size: m.Size, Mimetype: m.Mimetype, CreatedAt: obj.CreatedAt, UpdatedAt: obj.UpdatedAt}
	buf, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(buf) > max {
		buf, h.Truncated = buf[:max], true
	}
	if h.Truncated {
		// Do not cut a multi-byte character in two.
		for i := 0; i < 3 && len(buf) > 0 && buf[len(buf)-1]&0xC0 == 0x80; i++ {
			buf = buf[:len(buf)-1]
		}
		if len(buf) > 0 && buf[len(buf)-1] >= 0xC0 {
			buf = buf[:len(buf)-1]
		}
	}
	if strings.ContainsRune(string(buf), 0) || !validUTF8(buf) {
		h.Binary = true
		return h, nil
	}
	h.Text = string(buf)
	return h, nil
}

func validUTF8(b []byte) bool {
	for _, r := range string(b) {
		if r == '�' {
			return false
		}
	}
	return true
}
