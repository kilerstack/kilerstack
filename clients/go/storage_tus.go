package kilerstack

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const tusVersion = "1.0.0"

// ResumableOptions are the options of UploadResumable.
type ResumableOptions struct {
	ContentType  string
	CacheControl string
	Upsert       bool
	ChunkSize    int64 // bytes per PATCH; default 6 MiB
	// Retries is how many times one chunk may fail before the upload gives up (default 3).
	Retries  int
	Progress func(sent, total int64)
}

func tusMeta(kv [][2]string) string {
	parts := make([]string, 0, len(kv))
	for _, p := range kv {
		if p[1] == "" {
			continue
		}
		parts = append(parts, p[0]+" "+base64.StdEncoding.EncodeToString([]byte(p[1])))
	}
	return strings.Join(parts, ",")
}

// UploadResumable uploads a large object with the TUS 1.0.0 protocol. It sends the file in chunks,
// and after a network error it asks the server where it stopped and goes on from there.
func (f *FileAPI) UploadResumable(ctx context.Context, path string, r io.ReaderAt, size int64, o *ResumableOptions) error {
	if o == nil {
		o = &ResumableOptions{}
	}
	chunk := o.ChunkSize
	if chunk <= 0 {
		chunk = 6 << 20
	}
	retries := o.Retries
	if retries <= 0 {
		retries = 3
	}
	c := f.s.c
	endpoint := f.s.base() + "/upload/resumable"

	req, err := c.newRequest(ctx, http.MethodPost, endpoint, nil, c.bearer(ctx))
	if err != nil {
		return err
	}
	req.Header.Set("Tus-Resumable", tusVersion)
	req.Header.Set("Upload-Length", strconv.FormatInt(size, 10))
	req.Header.Set("Upload-Metadata", tusMeta([][2]string{
		{"bucketName", f.bucket}, {"objectName", strings.TrimPrefix(path, "/")},
		{"contentType", o.ContentType}, {"cacheControl", o.CacheControl},
	}))
	if o.Upsert {
		req.Header.Set("x-upsert", "true")
	}
	res, err := c.do(req, ServiceStorage)
	if err != nil {
		return err
	}
	res.Body.Close()
	loc := res.Header.Get("Location")
	if loc == "" {
		return errors.New("kilerstack storage: the server sent no upload location")
	}
	base, _ := url.Parse(endpoint)
	lu, err := base.Parse(loc)
	if err != nil {
		return err
	}
	uploadURL := lu.String()
	if size == 0 {
		if o.Progress != nil {
			o.Progress(0, 0)
		}
		return nil
	}

	var offset int64
	failures := 0
	for offset < size {
		n := chunk
		if size-offset < n {
			n = size - offset
		}
		newOff, err := f.tusPatch(ctx, uploadURL, offset, io.NewSectionReader(r, offset, n))
		if err != nil {
			var ae *APIError
			if errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != 408 && ae.Status != 409 {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failures++
			if failures > retries {
				return fmt.Errorf("kilerstack storage: resumable upload failed after %d tries: %w", retries, err)
			}
			cur, herr := f.tusOffset(ctx, uploadURL)
			if herr != nil {
				return herr
			}
			offset = cur
			continue
		}
		failures = 0
		offset = newOff
		if o.Progress != nil {
			o.Progress(offset, size)
		}
	}
	return nil
}

func (f *FileAPI) tusPatch(ctx context.Context, u string, offset int64, body io.Reader) (int64, error) {
	c := f.s.c
	req, err := c.newRequest(ctx, http.MethodPatch, u, body, c.bearer(ctx))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Tus-Resumable", tusVersion)
	req.Header.Set("Upload-Offset", strconv.FormatInt(offset, 10))
	req.Header.Set("Content-Type", "application/offset+octet-stream")
	res, err := c.do(req, ServiceStorage)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	n, err := strconv.ParseInt(res.Header.Get("Upload-Offset"), 10, 64)
	if err != nil {
		return 0, errors.New("kilerstack storage: the server sent no Upload-Offset")
	}
	return n, nil
}

func (f *FileAPI) tusOffset(ctx context.Context, u string) (int64, error) {
	c := f.s.c
	req, err := c.newRequest(ctx, http.MethodHead, u, nil, c.bearer(ctx))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Tus-Resumable", tusVersion)
	res, err := c.do(req, ServiceStorage)
	if err != nil {
		return 0, err
	}
	res.Body.Close()
	return strconv.ParseInt(res.Header.Get("Upload-Offset"), 10, 64)
}
