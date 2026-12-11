package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// tarGz archives a directory into dest (written under a temporary name and
// renamed at the end). Entry names are relative to dir. Symlinks and special
// files are skipped. It returns the size of the archive.
func tarGz(dir, dest string) (int64, error) { return tarGzCtx(context.Background(), dir, dest) }

// tarGzCtx is tarGz that stops (and removes the partial file) when ctx ends.
func tarGzCtx(ctx context.Context, dir, dest string) (int64, error) {
	return tarGzExtra(ctx, dir, dest, nil)
}

// tarGzExtra is tarGzCtx that first writes the extra files (name to content)
// at the top of the archive.
func tarGzExtra(ctx context.Context, dir, dest string, extra map[string][]byte) (int64, error) {
	tmp := dest + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	var walkErr error
	for name, data := range extra {
		hdr := &tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg, ModTime: time.Now()}
		if walkErr = tw.WriteHeader(hdr); walkErr == nil {
			_, walkErr = tw.Write(data)
		}
		if walkErr != nil {
			break
		}
	}
	if walkErr == nil && dir != "" {
		walkErr = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil || rel == "." {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() && !info.IsDir() {
				return nil
			}
			hdr, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return err
			}
			hdr.Name = filepath.ToSlash(rel)
			if info.IsDir() {
				hdr.Name += "/"
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if info.IsDir() {
				return nil
			}
			src, err := os.Open(p)
			if err != nil {
				return err
			}
			defer src.Close()
			_, err = io.Copy(tw, src)
			return err
		})
	}
	for _, c := range []interface{ Close() error }{tw, gz, f} {
		if err := c.Close(); err != nil && walkErr == nil {
			walkErr = err
		}
	}
	if walkErr != nil {
		os.Remove(tmp)
		return 0, walkErr
	}
	if err := os.Rename(tmp, dest); err != nil {
		return 0, err
	}
	st, err := os.Stat(dest)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

// untarGz extracts an archive made by tarGz into dir. It rejects any entry
// that would land outside dir.
func untarGz(src, dir string) error { return untarGzMode(src, dir, 0o700, 0o600) }

// untarGzMode is untarGz with the modes of the new directories and files.
func untarGzMode(src, dir string, dirMode, fileMode os.FileMode) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	root := filepath.Clean(dir) + string(filepath.Separator)
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(hdr.Name)
		if name == "." {
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		if path.IsAbs(name) || strings.HasPrefix(name, "../") || name == ".." || !strings.HasPrefix(target+string(filepath.Separator), root) {
			return fmt.Errorf("unsafe path in archive: %q", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, dirMode); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), dirMode); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fileMode)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
		default:
			// skip links and special files
		}
	}
}
