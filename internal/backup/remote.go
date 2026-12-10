package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strconv"
	"time"

	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/s3x"
)

// Off-server copies. Set these to send every backup to an S3-compatible bucket
// (Cloudflare R2, MinIO, AWS S3):
//
//	KILERSTACK_BACKUP_S3_ENDPOINT    https://<account>.r2.cloudflarestorage.com
//	KILERSTACK_BACKUP_S3_BUCKET      bucket name
//	KILERSTACK_BACKUP_S3_ACCESS_KEY  access key id
//	KILERSTACK_BACKUP_S3_SECRET_KEY  secret access key
//	KILERSTACK_BACKUP_S3_REGION      default "auto" (R2); "us-east-1" for MinIO and AWS
//	KILERSTACK_BACKUP_S3_PREFIX      optional key prefix; the instance name and project ref follow
//	KILERSTACK_BACKUP_S3_HEADER_TIMEOUT_SEC  wait for the bucket's answer, default 60
//
// A backup is taken locally first. The upload is a second step: if it fails, the backup stays valid,
// the error is logged, and the next nightly run uploads it again.

// remoteClient returns the bucket client, or nil when off-server copies are not set.
func remoteClient() (*s3x.Client, error) {
	cfg := s3x.Config{
		Endpoint:  names.Getenv("KILERSTACK_BACKUP_S3_ENDPOINT"),
		Bucket:    names.Getenv("KILERSTACK_BACKUP_S3_BUCKET"),
		AccessKey: names.Getenv("KILERSTACK_BACKUP_S3_ACCESS_KEY"),
		SecretKey: names.Getenv("KILERSTACK_BACKUP_S3_SECRET_KEY"),
		Region:    names.Getenv("KILERSTACK_BACKUP_S3_REGION"),
		Prefix:    names.Getenv("KILERSTACK_BACKUP_S3_PREFIX"),
	}
	if !cfg.Valid() {
		return nil, nil
	}
	if n, err := strconv.Atoi(names.Getenv("KILERSTACK_BACKUP_S3_HEADER_TIMEOUT_SEC")); err == nil && n > 0 {
		cfg.HeaderTimeout = time.Duration(n) * time.Second
	}
	return s3x.New(cfg)
}

// Remote reports whether off-server copies are on.
func Remote() bool { c, err := remoteClient(); return err != nil || c != nil }

func (s *Service) remoteKey(c *s3x.Client, ref, rel string) string {
	return c.Key(s.a.Cfg.Instance + "/" + ref + "/" + path.Base(rel))
}

// objectKey is the bucket key of one backup file; an encrypted copy ends in .enc.
func (s *Service) objectKey(c *s3x.Client, b *Backup, rel string, enc bool) string {
	k := s.remoteKey(c, b.Ref, rel)
	if enc {
		k += ".enc"
	}
	return k
}

// upload copies the files of a backup to the bucket and marks the row. With
// KILERSTACK_BACKUP_ENCRYPTION_KEY the copies are encrypted (crypt.go): the
// dumps hold user data and auth tables, so the bucket should not see them.
func (s *Service) upload(ctx context.Context, b *Backup) error {
	c, err := remoteClient()
	if err != nil {
		return err
	}
	if c == nil {
		return nil
	}
	key := encryptionKey()
	enc := key != ""
	for _, rel := range []string{b.Path, b.StoragePath} {
		if rel == "" {
			continue
		}
		p, err := s.abs(rel)
		if err != nil {
			return err
		}
		src := p
		if enc {
			src = p + ".enc.part"
			if err := encryptFile(key, p, src); err != nil {
				return fmt.Errorf("encrypt %s: %w", path.Base(rel), err)
			}
		}
		uctx, cancel := context.WithTimeout(ctx, uploadTimeout())
		err = c.Put(uctx, s.objectKey(c, b, rel, enc), src)
		cancel()
		if enc {
			os.Remove(src)
		}
		if err != nil {
			return err
		}
	}
	_, err = s.a.Manager.Meta.Exec(ctx, `update backups set remote_at = now(), remote_encrypted = $2 where id = $1`, b.ID, enc)
	if err == nil {
		b.Remote, b.RemoteEnc = true, enc
		s.a.Log.Info("backup uploaded", "ref", b.Ref, "id", b.ID, "encrypted", enc)
	}
	return err
}

// syncRemote uploads backups that have no off-server copy yet (a failed upload, or backups from
// before the bucket was set). At most max per call, newest first.
func (s *Service) syncRemote(ctx context.Context, max int) {
	if c, err := remoteClient(); c == nil && err == nil {
		return
	} else if err != nil {
		s.a.Log.Error("backup bucket settings", "err", err)
		return
	}
	all, err := s.List(ctx, "")
	if err != nil {
		return
	}
	n := 0
	for i := range all {
		b := &all[i]
		if b.Remote || n >= max {
			continue
		}
		if p, err := s.abs(b.Path); err != nil || !fileExists(p) {
			continue
		}
		n++
		unlock := s.lock(b.Ref)
		err := s.upload(ctx, b)
		unlock()
		if err != nil {
			s.a.Log.Error("backup upload failed", "ref", b.Ref, "id", b.ID, "err", err)
			return // the bucket is probably down: try again next run
		}
	}
}

// removeRemote deletes the bucket copy of a backup. Missing objects pass.
func (s *Service) removeRemote(ctx context.Context, b *Backup) error {
	c, err := remoteClient()
	if err != nil || c == nil || !b.Remote {
		return err
	}
	for _, rel := range []string{b.Path, b.StoragePath} {
		if rel == "" {
			continue
		}
		if err := c.Delete(ctx, s.objectKey(c, b, rel, b.RemoteEnc)); err != nil {
			return err
		}
	}
	return nil
}

// ensureLocal fetches the files of a backup from the bucket when they are not on disk
// (the disk was lost or cleaned). It does nothing for a backup that has no remote copy.
func (s *Service) ensureLocal(ctx context.Context, b *Backup) error {
	c, err := remoteClient()
	if err != nil {
		return err
	}
	for _, rel := range []string{b.Path, b.StoragePath} {
		if rel == "" {
			continue
		}
		p, err := s.abs(rel)
		if err != nil {
			return err
		}
		if fileExists(p) {
			continue
		}
		if c == nil || !b.Remote {
			return fmt.Errorf("backup file %s is missing and has no off-server copy", path.Base(rel))
		}
		dest := p
		if b.RemoteEnc {
			dest = p + ".enc.part"
		}
		fctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		err = c.Get(fctx, s.objectKey(c, b, rel, b.RemoteEnc), dest)
		cancel()
		if err != nil {
			return fmt.Errorf("fetch %s from the bucket: %w", path.Base(rel), err)
		}
		if b.RemoteEnc {
			key := encryptionKey()
			err := errors.New("the bucket copy is encrypted: set KILERSTACK_BACKUP_ENCRYPTION_KEY")
			if key != "" {
				err = DecryptFile(key, dest, p)
			}
			os.Remove(dest)
			if err != nil {
				return fmt.Errorf("decrypt %s: %w", path.Base(rel), err)
			}
		}
	}
	return nil
}

// Check tries the bucket settings. It returns an error that says what is wrong, or ErrRemoteOff.
func Check(ctx context.Context) error {
	c, err := remoteClient()
	if err != nil {
		return err
	}
	if c == nil {
		return ErrRemoteOff
	}
	return c.Check(ctx)
}

// ErrRemoteOff is returned by Check when no bucket is set.
var ErrRemoteOff = fmt.Errorf("off-server backups are not set (KILERSTACK_BACKUP_S3_ENDPOINT, _BUCKET, _ACCESS_KEY, _SECRET_KEY)")
