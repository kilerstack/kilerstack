// Package backup makes, lists, prunes and restores project backups.
//
// A backup is a pg_dump -Fc file of the whole project database (taken inside
// the Postgres container, streamed to the data dir) plus a tar.gz of the
// project's storage directory and one of its Edge Functions, when they exist:
//
//	<data dir>/backups/<ref>/<UTC timestamp>.dump
//	<data dir>/backups/<ref>/<UTC timestamp>.storage.tar.gz
//	<data dir>/backups/<ref>/<UTC timestamp>.functions.tar.gz
//
// The functions archive holds the files of functions/<ref>/ and a snapshot of
// the function rows and settings (functions.SnapshotFile). Secret values are
// never in a backup.
//
// The rows live in the meta DB table "backups". A project that is deleted
// keeps its backups, so it can still be restored into a new project.
package backup

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0500_backups.sql
var backupsSQL string

//go:embed sql/0510_backups_remote.sql
var backupsRemoteSQL string

//go:embed sql/0520_backups_remote_encrypted.sql
var backupsRemoteEncSQL string

//go:embed sql/0530_backups_functions.sql
var backupsFunctionsSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0500_backups", Target: dbschema.Meta, SQL: backupsSQL})
	dbschema.Register(dbschema.Migration{ID: "0510_backups_remote", Target: dbschema.Meta, SQL: backupsRemoteSQL})
	dbschema.Register(dbschema.Migration{ID: "0520_backups_remote_encrypted", Target: dbschema.Meta, SQL: backupsRemoteEncSQL})
	dbschema.Register(dbschema.Migration{ID: "0530_backups_functions", Target: dbschema.Meta, SQL: backupsFunctionsSQL})
}

// Backup kinds.
const (
	KindManual    = "manual"
	KindNightly   = "nightly"
	KindPreDelete = "pre-delete" // taken by the panel before it deletes a project
	// KindPreUninstall is taken before a plugin is uninstalled (internal/plugin).
	KindPreUninstall = "pre-uninstall"
)

// ErrNotFound is returned for an unknown backup ID.
var ErrNotFound = errors.New("backup not found")

// Backup is one row of the backups table.
type Backup struct {
	ID          int64  `json:"id"`
	Ref         string `json:"ref"`
	ProjectName string `json:"project_name"`
	Path        string `json:"path"` // relative to the data dir
	Size        int64  `json:"size"`
	StoragePath string `json:"storage_path,omitempty"`
	StorageSize int64  `json:"storage_size"`
	// FunctionsPath is the Edge Functions archive (files, rows and settings).
	FunctionsPath string    `json:"functions_path,omitempty"`
	FunctionsSize int64     `json:"functions_size"`
	Kind          string    `json:"kind"`
	CreatedAt     time.Time `json:"created_at"`
	Remote        bool      `json:"remote"`           // a copy is in the off-server bucket
	RemoteEnc     bool      `json:"remote_encrypted"` // that copy is encrypted (objects end in .enc)
}

const cols = `id, ref, project_name, path, size, coalesce(storage_path, ''), storage_size, coalesce(functions_path, ''), functions_size,
	kind, created_at, remote_at is not null, remote_encrypted`

func (b *Backup) scan(row pgx.Row) error {
	return row.Scan(&b.ID, &b.Ref, &b.ProjectName, &b.Path, &b.Size, &b.StoragePath, &b.StorageSize, &b.FunctionsPath, &b.FunctionsSize,
		&b.Kind, &b.CreatedAt, &b.Remote, &b.RemoteEnc)
}

// files lists the files of a backup (relative to the data dir).
func (b *Backup) files() []string {
	out := []string{b.Path}
	for _, rel := range []string{b.StoragePath, b.FunctionsPath} {
		if rel != "" {
			out = append(out, rel)
		}
	}
	return out
}

// Service runs backup operations for one app.
type Service struct {
	a *app.App

	mu    sync.Mutex
	locks map[string]*sync.Mutex // one backup at a time per project
}

var (
	svcMu sync.Mutex
	svcs  = map[*app.App]*Service{}
)

// For returns the service of an app (one per app).
func For(a *app.App) *Service {
	svcMu.Lock()
	defer svcMu.Unlock()
	s := svcs[a]
	if s == nil {
		s = &Service{a: a, locks: map[string]*sync.Mutex{}}
		svcs[a] = s
	}
	return s
}

func (s *Service) lock(ref string) func() {
	s.mu.Lock()
	l := s.locks[ref]
	if l == nil {
		l = &sync.Mutex{}
		s.locks[ref] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (s *Service) abs(rel string) (string, error) {
	p := filepath.Join(s.a.Cfg.DataDir, filepath.FromSlash(rel))
	if rel == "" || !strings.HasPrefix(p, filepath.Clean(s.a.Cfg.DataDir)+string(filepath.Separator)) {
		return "", fmt.Errorf("bad backup path %q", rel)
	}
	return p, nil
}

// Run takes a backup of one project now.
func (s *Service) Run(ctx context.Context, ref, kind string) (*Backup, error) {
	p, err := s.a.Manager.Get(ctx, ref)
	if err != nil {
		return nil, err
	}
	defer s.lock(ref)()

	ts := time.Now().UTC().Format("20060102T150405Z")
	relDir := filepath.ToSlash(filepath.Join("backups", ref))
	dir, err := s.abs(relDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	b := &Backup{Ref: ref, ProjectName: p.Name, Kind: kind, Path: relDir + "/" + ts + ".dump"}
	dumpPath, _ := s.abs(b.Path)
	// A stuck pg_dump or tar must not hold the project lock (and the nightly loop) forever.
	dctx, cancel := context.WithTimeout(ctx, dumpTimeout())
	defer cancel()
	if err := s.dump(dctx, p.DBName, dumpPath); err != nil {
		os.Remove(dumpPath)
		return nil, err
	}
	st, err := os.Stat(dumpPath)
	if err != nil {
		return nil, err
	}
	b.Size = st.Size()

	storageDir := filepath.Join(s.a.Cfg.DataDir, "storage", ref)
	if info, err := os.Stat(storageDir); err == nil && info.IsDir() {
		b.StoragePath = relDir + "/" + ts + ".storage.tar.gz"
		tarPath, _ := s.abs(b.StoragePath)
		n, err := tarGzCtx(dctx, storageDir, tarPath)
		if err != nil {
			os.Remove(dumpPath)
			os.Remove(tarPath)
			return nil, fmt.Errorf("storage archive: %w", err)
		}
		b.StorageSize = n
	}
	removeAll := func() {
		for _, rel := range b.files() {
			if p, err := s.abs(rel); err == nil {
				os.Remove(p)
			}
		}
	}
	fnDir := filepath.Join(s.a.Cfg.DataDir, "functions", ref)
	extra, err := partFiles(dctx, s.a, ref)
	if err != nil {
		removeAll()
		return nil, fmt.Errorf("functions archive: %w", err)
	}
	if info, err := os.Stat(fnDir); err != nil || !info.IsDir() {
		fnDir = ""
	}
	if fnDir != "" || len(extra) > 0 {
		b.FunctionsPath = relDir + "/" + ts + ".functions.tar.gz"
		tarPath, _ := s.abs(b.FunctionsPath)
		n, err := s.functionsArchive(dctx, ref, fnDir, tarPath, extra)
		if err != nil {
			removeAll()
			os.Remove(tarPath)
			return nil, fmt.Errorf("functions archive: %w", err)
		}
		b.FunctionsSize = n
	}
	err = s.a.Manager.Meta.QueryRow(ctx, `insert into backups (ref, project_name, path, size, storage_path, storage_size,
		functions_path, functions_size, kind)
		values ($1, $2, $3, $4, nullif($5, ''), $6, nullif($7, ''), $8, $9) returning id, created_at`,
		b.Ref, b.ProjectName, b.Path, b.Size, b.StoragePath, b.StorageSize, b.FunctionsPath, b.FunctionsSize, b.Kind).Scan(&b.ID, &b.CreatedAt)
	if err != nil {
		removeAll()
		return nil, err
	}
	s.a.Log.Info("backup done", "ref", ref, "id", b.ID, "size", b.Size, "storage_size", b.StorageSize,
		"functions_size", b.FunctionsSize, "kind", kind)
	if err := s.upload(ctx, b); err != nil {
		// The local backup is good. The next run uploads it again.
		s.a.Log.Error("backup upload failed", "ref", ref, "id", b.ID, "err", err)
	}
	return b, nil
}

// dump streams pg_dump -Fc from the Postgres container into a file. The file
// appears under its final name only after pg_dump succeeded.
func (s *Service) dump(ctx context.Context, db, dest string) error {
	tmp := dest + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	var errb bytes.Buffer
	cmd := exec.CommandContext(ctx, s.a.Cfg.DockerBin, "exec", s.a.Cfg.DBHost(),
		"pg_dump", "-U", "supabase_admin", "-d", db, "-Fc")
	cmd.Stdout, cmd.Stderr = f, &errb
	cmd.WaitDelay = 10 * time.Second // after a timeout, do not wait for the pipes forever
	runErr := cmd.Run()
	if cerr := f.Close(); runErr == nil {
		runErr = cerr
	}
	if runErr != nil {
		os.Remove(tmp)
		return fmt.Errorf("pg_dump: %s", strings.TrimSpace(errb.String()+" "+runErr.Error()))
	}
	return os.Rename(tmp, dest)
}

// List returns backups, newest first. An empty ref lists all projects.
func (s *Service) List(ctx context.Context, ref string) ([]Backup, error) {
	rows, err := s.a.Manager.Meta.Query(ctx, `select `+cols+` from backups where ($1 = '' or ref = $1) order by created_at desc, id desc`, ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Backup{}
	for rows.Next() {
		var b Backup
		if err := b.scan(rows); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// Get returns one backup.
func (s *Service) Get(ctx context.Context, id int64) (*Backup, error) {
	var b Backup
	err := b.scan(s.a.Manager.Meta.QueryRow(ctx, `select `+cols+` from backups where id = $1`, id))
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &b, nil
}

// Delete removes the files and the row of a backup.
func (s *Service) Delete(ctx context.Context, id int64) error {
	b, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	for _, rel := range b.files() {
		p, err := s.abs(rel)
		if err != nil {
			return err
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := s.removeRemote(ctx, b); err != nil {
		s.a.Log.Error("backup bucket delete failed; the object may stay", "ref", b.Ref, "id", id, "err", err)
	}
	_, err = s.a.Manager.Meta.Exec(ctx, `delete from backups where id = $1`, id)
	return err
}

// Prune applies the retention rule to the nightly backups of one project and
// returns how many it deleted. Manual backups stay until someone deletes them.
func (s *Service) Prune(ctx context.Context, ref string) (int, error) {
	all, err := s.List(ctx, ref)
	if err != nil {
		return 0, err
	}
	var list []Backup
	for _, b := range all {
		if b.Kind == KindNightly {
			list = append(list, b)
		}
	}
	items := make([]Item, len(list))
	for i, b := range list {
		items[i] = Item{ID: b.ID, CreatedAt: b.CreatedAt}
	}
	keep := Retain(items, time.Now(), KeepDays, KeepWeeks)
	n := 0
	for _, b := range list {
		if keep[b.ID] {
			continue
		}
		if err := s.Delete(ctx, b.ID); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// RunAllResult is the outcome for one project of a nightly run.
type RunAllResult struct {
	Ref    string      `json:"ref"` // "_meta" for the meta DB
	Backup *Backup     `json:"backup,omitempty"`
	Meta   *MetaResult `json:"meta,omitempty"` // set for the "_meta" entry
	Pruned int         `json:"pruned"`
	Error  string      `json:"error,omitempty"`
}

// RunAll backs up every project that is not half-created, then prunes. It
// continues after an error and reports each project.
func (s *Service) RunAll(ctx context.Context, kind string) ([]RunAllResult, error) {
	ps, err := s.a.Manager.List(ctx)
	if err != nil {
		return nil, err
	}
	defer s.syncMeta(ctx)       // the newest meta backup, when its upload failed
	defer s.syncRemote(ctx, 20) // after the new backups: also retries earlier failed uploads
	var out []RunAllResult
	for _, p := range ps {
		if p.Status == project.StatusCreating {
			continue
		}
		r := RunAllResult{Ref: p.Ref}
		b, err := s.Run(ctx, p.Ref, kind)
		if err != nil {
			r.Error = err.Error()
			s.a.Log.Error("backup failed", "ref", p.Ref, "err", err)
		} else {
			r.Backup = b
			if r.Pruned, err = s.Prune(ctx, p.Ref); err != nil {
				r.Error = "prune: " + err.Error()
			}
		}
		out = append(out, r)
	}
	// The meta DB last: it then lists the backups of this run.
	m := RunAllResult{Ref: metaRef}
	if m.Meta, err = s.RunMeta(ctx); err != nil {
		m.Error = err.Error()
		s.a.Log.Error("meta backup failed", "err", err)
	}
	out = append(out, m)
	return out, nil
}

// Hour returns the local hour of the nightly backup (KILERSTACK_BACKUP_HOUR,
// default 3). The second result is false when KILERSTACK_BACKUP=off.
func Hour() (int, bool) {
	if strings.EqualFold(names.Getenv("KILERSTACK_BACKUP"), "off") {
		return 0, false
	}
	h := 3
	if v := strings.TrimSpace(names.Getenv("KILERSTACK_BACKUP_HOUR")); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n >= 0 && n <= 23 {
			h = n
		}
	}
	return h, true
}

// Loop runs the nightly backup until ctx ends. serve starts it in a goroutine.
func (s *Service) Loop(ctx context.Context) {
	hour, on := Hour()
	if !on {
		s.a.Log.Info("nightly backup is off (KILERSTACK_BACKUP=off)")
		return
	}
	// Catch up a missed run (the server was down at the backup hour). Wait a
	// little so a restart loop does not start a backup each time.
	if last := s.lastNightly(ctx); !last.IsZero() && time.Since(last) > maxAge() {
		s.a.Log.Warn("last nightly backup is late; running one soon", "last", last.Format(time.RFC3339))
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Minute):
		}
		s.nightly(ctx)
	}
	for {
		next := NextRun(time.Now(), hour)
		s.a.Log.Info("next nightly backup", "at", next.Format(time.RFC3339))
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
		s.nightly(ctx)
	}
}

// nightly runs one nightly backup of everything, logs the outcome and alerts on problems.
func (s *Service) nightly(ctx context.Context) {
	res, err := s.RunAll(ctx, KindNightly)
	if err != nil {
		s.a.Log.Error("nightly backup failed", "err", err)
	} else {
		failed := 0
		for _, r := range res {
			if r.Error != "" {
				failed++
			}
		}
		s.a.Log.Info("nightly backup finished", "projects", len(res)-1, "failed", failed)
	}
	if ctx.Err() == nil {
		s.reportRun(ctx, res, err)
	}
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
