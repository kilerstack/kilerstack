package functions

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"strings"
)

// normalizeArchive lets the deploy API accept a zip as well as a tar.gz. A zip
// (magic "PK") is converted to a tar.gz stream in memory, entry by entry, so
// Extract applies the same path checks and limits to both.
func normalizeArchive(r io.Reader) (io.Reader, error) {
	head := make([]byte, 4)
	n, err := io.ReadFull(r, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, err
	}
	head = head[:n]
	rest := io.MultiReader(bytes.NewReader(head), r)
	if !(n == 4 && head[0] == 'P' && head[1] == 'K' && (head[2] == 3 || head[2] == 5)) {
		return rest, nil
	}
	data, err := io.ReadAll(io.LimitReader(rest, MaxArchiveBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxArchiveBytes {
		return nil, bad("archive is larger than %d MB", MaxArchiveBytes>>20)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, bad("bad zip archive: %v", err)
	}
	if len(zr.File) > maxEntries {
		return nil, bad("archive has more than %d entries", maxEntries)
	}
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	var total int64
	for _, f := range zr.File {
		name := strings.ReplaceAll(f.Name, "\\", "/")
		mode := f.Mode()
		switch {
		case f.FileInfo().IsDir():
			if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
				return nil, err
			}
		case mode.IsRegular():
			if f.UncompressedSize64 > maxFileBytes {
				return nil, bad("file %s is larger than %d MB", f.Name, maxFileBytes>>20)
			}
			if total += int64(f.UncompressedSize64); total > maxExtractedBytes {
				return nil, bad("archive holds more than %d MB of files", maxExtractedBytes>>20)
			}
			rc, err := f.Open()
			if err != nil {
				return nil, bad("bad zip entry %s: %v", f.Name, err)
			}
			hdr := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(f.UncompressedSize64)}
			if err := tw.WriteHeader(hdr); err != nil {
				rc.Close()
				return nil, err
			}
			// Copy at most the declared size: a lying header cannot inflate memory.
			if _, err := io.Copy(tw, io.LimitReader(rc, int64(f.UncompressedSize64))); err != nil {
				rc.Close()
				return nil, bad("bad zip entry %s: %v", f.Name, err)
			}
			rc.Close()
		default:
			// A link or special file: write a symlink header so Extract refuses the archive, as it does for a tar.
			if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: "x"}); err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return &out, nil
}
