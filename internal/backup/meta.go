package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/names"
)

// Meta backup. The project dumps alone cannot bring a lost server back: the
// meta DB holds each project's JWT secret and API keys (every installed app
// has them built in), its auth and functions settings, and the backup index.
// The nightly run therefore also writes
//
//	<data dir>/backups/_meta/<UTC timestamp>.meta.dump     pg_dump -Fc of the meta DB
//	<data dir>/backups/_meta/<UTC timestamp>.globals.sql   pg_dumpall --globals-only --no-role-passwords
//
// and, when a bucket and KILERSTACK_BACKUP_ENCRYPTION_KEY are set, uploads both
// encrypted (crypt.go) to <prefix>/<instance>/_meta/<file>.enc. A marker file
// <timestamp>.uploaded records the upload. Retention is the nightly rule.
// Restore steps: docs/ops.md, "Lost server".

const metaRef = "_meta"

// MetaResult is the outcome of one meta backup.
type MetaResult struct {
	Path    string `json:"path"` // meta dump, relative to the data dir
	Size    int64  `json:"size"`
	Remote  bool   `json:"remote"`
	Warning string `json:"warning,omitempty"`
}

func (s *Service) metaDir() (string, string, error) {
	rel := filepath.ToSlash(filepath.Join("backups", metaRef))
	dir, err := s.abs(rel)
	return rel, dir, err
}

// RunMeta dumps the meta DB and the cluster roles, uploads them when it can,
// and prunes old meta backups.
func (s *Service) RunMeta(ctx context.Context) (*MetaResult, error) {
	defer s.lock(metaRef)()
	rel, dir, err := s.metaDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	ts := time.Now().UTC().Format("20060102T150405Z")
	dumpPath := filepath.Join(dir, ts+".meta.dump")
	globalsPath := filepath.Join(dir, ts+".globals.sql")

	dctx, cancel := context.WithTimeout(ctx, dumpTimeout())
	defer cancel()
	if err := s.dump(dctx, names.Current().MetaDB, dumpPath); err != nil {
		return nil, fmt.Errorf("meta dump: %w", err)
	}
	if err := s.dumpGlobals(dctx, globalsPath); err != nil {
		os.Remove(dumpPath)
		return nil, fmt.Errorf("globals dump: %w", err)
	}
	st, err := os.Stat(dumpPath)
	if err != nil {
		return nil, err
	}
	res := &MetaResult{Path: rel + "/" + ts + ".meta.dump", Size: st.Size()}
	s.a.Log.Info("meta backup done", "size", res.Size)

	switch err := s.uploadMeta(ctx, dir, ts); {
	case errors.Is(err, errMetaNoKey):
		res.Warning = err.Error()
	case err != nil:
		// The local copy is good; the next run tries the newest one again.
		res.Warning = "upload failed: " + err.Error()
		s.a.Log.Error("meta backup upload failed", "err", err)
	default:
		res.Remote = remoteOn()
	}
	if err := s.pruneMeta(ctx, dir); err != nil {
		s.a.Log.Error("meta backup prune failed", "err", err)
	}
	return res, nil
}

var errMetaNoKey = errors.New("the meta backup stays on this server: set KILERSTACK_BACKUP_ENCRYPTION_KEY to send it to the bucket")

func remoteOn() bool { c, err := remoteClient(); return err == nil && c != nil }

// uploadMeta sends the two files of one meta backup, encrypted. It returns nil
// when no bucket is set (nothing to do).
func (s *Service) uploadMeta(ctx context.Context, dir, ts string) error {
	c, err := remoteClient()
	if err != nil || c == nil {
		return err
	}
	key := encryptionKey()
	if key == "" {
		return errMetaNoKey
	}
	for _, name := range []string{ts + ".meta.dump", ts + ".globals.sql"} {
		enc := filepath.Join(dir, name+".enc.part")
		if err := encryptFile(key, filepath.Join(dir, name), enc); err != nil {
			os.Remove(enc)
			return err
		}
		uctx, cancel := context.WithTimeout(ctx, uploadTimeout())
		err := c.Put(uctx, s.remoteKey(c, metaRef, name+".enc"), enc)
		cancel()
		os.Remove(enc)
		if err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ts+".uploaded"), nil, 0o600); err != nil {
		return err
	}
	s.a.Log.Info("meta backup uploaded", "ts", ts)
	return nil
}

// metaStamps returns the timestamps of the local meta backups, newest first.
func metaStamps(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if ts, ok := strings.CutSuffix(e.Name(), ".meta.dump"); ok {
			if _, err := time.Parse("20060102T150405Z", ts); err == nil {
				out = append(out, ts)
			}
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out, nil
}

// syncMeta uploads the newest meta backup when it has no off-server copy yet.
func (s *Service) syncMeta(ctx context.Context) {
	if !remoteOn() || encryptionKey() == "" {
		return
	}
	defer s.lock(metaRef)()
	_, dir, err := s.metaDir()
	if err != nil {
		return
	}
	stamps, err := metaStamps(dir)
	if err != nil || len(stamps) == 0 || fileExists(filepath.Join(dir, stamps[0]+".uploaded")) {
		return
	}
	if err := s.uploadMeta(ctx, dir, stamps[0]); err != nil {
		s.a.Log.Error("meta backup upload failed", "err", err)
	}
}

// pruneMeta applies the nightly retention rule to the meta backups, on disk and in the bucket.
func (s *Service) pruneMeta(ctx context.Context, dir string) error {
	stamps, err := metaStamps(dir)
	if err != nil {
		return err
	}
	items := make([]Item, 0, len(stamps))
	for i, ts := range stamps {
		t, _ := time.Parse("20060102T150405Z", ts)
		items = append(items, Item{ID: int64(i), CreatedAt: t})
	}
	keep := Retain(items, time.Now(), KeepDays, KeepWeeks)
	c, _ := remoteClient()
	var errs []error
	for i, ts := range stamps {
		if keep[int64(i)] {
			continue
		}
		uploaded := fileExists(filepath.Join(dir, ts+".uploaded"))
		ok := true
		for _, name := range []string{ts + ".meta.dump", ts + ".globals.sql"} {
			if c != nil && uploaded {
				if err := c.Delete(ctx, s.remoteKey(c, metaRef, name+".enc")); err != nil {
					errs, ok = append(errs, err), false
					continue // keep the files and the marker: a later run tries again
				}
			}
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
				errs, ok = append(errs, err), false
			}
		}
		if ok {
			os.Remove(filepath.Join(dir, ts+".uploaded"))
		}
	}
	return errors.Join(errs...)
}

// dumpGlobals writes the cluster roles (no passwords: kilerstack sets them on start).
func (s *Service) dumpGlobals(ctx context.Context, dest string) error {
	tmp := dest + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	var errb bytes.Buffer
	cmd := exec.CommandContext(ctx, s.a.Cfg.DockerBin, "exec", s.a.Cfg.DBHost(),
		"pg_dumpall", "-U", "supabase_admin", "--globals-only", "--no-role-passwords")
	cmd.Stdout, cmd.Stderr = f, &errb
	cmd.WaitDelay = 10 * time.Second
	runErr := cmd.Run()
	if cerr := f.Close(); runErr == nil {
		runErr = cerr
	}
	if runErr != nil {
		os.Remove(tmp)
		return fmt.Errorf("pg_dumpall: %s", strings.TrimSpace(errb.String()+" "+runErr.Error()))
	}
	return os.Rename(tmp, dest)
}

// newestMeta returns the time of the newest local meta backup and of the newest uploaded one.
func (s *Service) newestMeta() (local, remote time.Time) {
	_, dir, err := s.metaDir()
	if err != nil {
		return
	}
	stamps, _ := metaStamps(dir)
	for _, ts := range stamps {
		t, _ := time.Parse("20060102T150405Z", ts)
		if local.IsZero() {
			local = t
		}
		if fileExists(filepath.Join(dir, ts+".uploaded")) {
			remote = t
			break
		}
	}
	return
}
