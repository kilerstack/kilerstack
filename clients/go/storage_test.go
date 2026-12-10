package kilerstack

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func storageClient(t *testing.T, h func(w http.ResponseWriter, r *http.Request, rec recorded)) (*Client, *recorder) {
	rec := &recorder{h: h}
	c, _ := newTestClient(t, rec)
	return c, rec
}

func TestBucketCalls(t *testing.T) {
	c, rec := storageClient(t, func(w http.ResponseWriter, r *http.Request, _ recorded) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/bucket"):
			writeJSON(w, 200, []any{map[string]any{"id": "a", "name": "a", "public": true, "file_size_limit": 1024, "allowed_mime_types": []string{"image/*"}}})
		case r.Method == http.MethodGet:
			writeJSON(w, 200, map[string]any{"id": "a", "name": "a", "public": false})
		default:
			writeJSON(w, 200, map[string]any{"message": "ok"})
		}
	})
	ctx := context.Background()
	s := c.Storage
	list, err := s.ListBuckets(ctx)
	mustNoErr(t, err)
	if len(list) != 1 || !list[0].Public || *list[0].FileSizeLimit != 1024 || list[0].AllowedMimeTypes[0] != "image/*" {
		t.Fatalf("list: %+v", list)
	}
	b, err := s.GetBucket(ctx, "a b")
	mustNoErr(t, err)
	mustEq(t, "get id", b.ID, "a")
	mustEq(t, "get path", rec.last().Path, "/p/abc/storage/v1/bucket/a%20b")

	mustNoErr(t, s.CreateBucket(ctx, "pics", BucketOptions{Public: true, FileSizeLimit: 5, AllowedMimeTypes: []string{"image/png"}}))
	m := rec.last().json(t)
	mustEq(t, "create method", rec.last().Method, "POST")
	mustEq(t, "create id", m["id"], any("pics"))
	mustEq(t, "create name", m["name"], any("pics"))
	mustEq(t, "create public", m["public"], any(true))
	mustEq(t, "create limit", m["file_size_limit"], any(float64(5)))

	mustNoErr(t, s.UpdateBucket(ctx, "pics", BucketOptions{Public: false}))
	m = rec.last().json(t)
	mustEq(t, "update method", rec.last().Method, "PUT")
	if _, has := m["id"]; has {
		t.Fatalf("update must not send id: %v", m)
	}
	mustNoErr(t, s.EmptyBucket(ctx, "pics"))
	mustEq(t, "empty", rec.last().Method+" "+rec.last().Path, "POST /p/abc/storage/v1/bucket/pics/empty")
	mustNoErr(t, s.DeleteBucket(ctx, "pics"))
	mustEq(t, "delete", rec.last().Method+" "+rec.last().Path, "DELETE /p/abc/storage/v1/bucket/pics")
}

func TestUploadUpdateHeadersAndResult(t *testing.T) {
	c, rec := storageClient(t, func(w http.ResponseWriter, r *http.Request, _ recorded) {
		writeJSON(w, 200, map[string]any{"Id": "oid", "Key": "pics/dir/a b#.png"})
	})
	ctx := context.Background()
	f := c.Storage.From("pics")
	res, err := f.Upload(ctx, "/dir/a b#.png", strings.NewReader("data"), &FileOptions{ContentType: "image/png", CacheControl: "3600", Upsert: true})
	mustNoErr(t, err)
	r := rec.last()
	mustEq(t, "method", r.Method, "POST")
	mustEq(t, "path", r.Path, "/p/abc/storage/v1/object/pics/dir/a%20b%23.png")
	mustEq(t, "content-type", r.Header.Get("Content-Type"), "image/png")
	mustEq(t, "cache-control", r.Header.Get("Cache-Control"), "max-age=3600")
	mustEq(t, "upsert", r.Header.Get("x-upsert"), "true")
	mustEq(t, "body", string(r.Body), "data")
	mustEq(t, "result id", res.ID, "oid")
	mustEq(t, "result path", res.Path, "dir/a b#.png")
	mustEq(t, "result full path", res.FullPath, "pics/dir/a b#.png")

	_, err = f.Update(ctx, "x.bin", bytes.NewReader([]byte{1, 2}), nil)
	mustNoErr(t, err)
	mustEq(t, "update method", rec.last().Method, "PUT")
	mustEq(t, "default content-type", rec.last().Header.Get("Content-Type"), "application/octet-stream")
	mustEq(t, "no upsert", rec.last().Header.Get("x-upsert"), "")
}

func TestStorageErrorIsTyped(t *testing.T) {
	c, _ := storageClient(t, func(w http.ResponseWriter, r *http.Request, _ recorded) {
		writeJSON(w, 404, map[string]any{"statusCode": "404", "error": "not_found", "message": "Object not found"})
	})
	_, err := c.Storage.From("b").Download(context.Background(), "x", nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 404 || ae.Code != "not_found" || ae.Service != ServiceStorage {
		t.Fatalf("error: %#v", err)
	}
	ok, err := c.Storage.From("b").Exists(context.Background(), "x")
	mustNoErr(t, err)
	mustEq(t, "exists", ok, false)
}

func TestDownloadAndTransform(t *testing.T) {
	c, rec := storageClient(t, func(w http.ResponseWriter, r *http.Request, _ recorded) { _, _ = w.Write([]byte("bytes")) })
	ctx := context.Background()
	f := c.Storage.From("pics")
	b, err := f.Download(ctx, "dir/a.png", nil)
	mustNoErr(t, err)
	mustEq(t, "body", string(b), "bytes")
	mustEq(t, "plain path", rec.last().Path, "/p/abc/storage/v1/object/pics/dir/a.png")
	_, err = f.Download(ctx, "dir/a.png", &Transform{Width: 100, Height: 50, Resize: "contain", Quality: 70})
	mustNoErr(t, err)
	mustEq(t, "render path", rec.last().Path, "/p/abc/storage/v1/render/image/authenticated/pics/dir/a.png")
	q, _ := url.ParseQuery(rec.last().Query)
	mustEq(t, "width", q.Get("width"), "100")
	mustEq(t, "height", q.Get("height"), "50")
	mustEq(t, "resize", q.Get("resize"), "contain")
	mustEq(t, "quality", q.Get("quality"), "70")
	_, err = f.Download(ctx, "dir/a.png", &Transform{})
	mustNoErr(t, err)
	mustEq(t, "empty transform is a plain download", rec.last().Path, "/p/abc/storage/v1/object/pics/dir/a.png")
	var buf bytes.Buffer
	mustNoErr(t, f.DownloadTo(ctx, "x", nil, &buf))
	mustEq(t, "DownloadTo", buf.String(), "bytes")
}

func TestListRemoveMoveCopyInfo(t *testing.T) {
	c, rec := storageClient(t, func(w http.ResponseWriter, r *http.Request, _ recorded) {
		switch {
		case strings.Contains(r.URL.Path, "/object/list/"):
			writeJSON(w, 200, []any{map[string]any{"name": "a.txt", "id": "i1"}, map[string]any{"name": "dir", "id": nil}})
		case strings.Contains(r.URL.Path, "/object/info/"):
			writeJSON(w, 200, map[string]any{"id": "i1", "name": "a.txt", "size": 7, "content_type": "text/plain", "etag": "e"})
		case r.Method == http.MethodDelete:
			writeJSON(w, 200, []any{map[string]any{"name": "a.txt"}})
		default:
			writeJSON(w, 200, map[string]any{"message": "ok"})
		}
	})
	ctx := context.Background()
	f := c.Storage.From("pics")
	l, err := f.List(ctx, "dir", &ListOptions{Limit: 5, Offset: 10, SortBy: SortBy{"created_at", "desc"}, Search: "a"})
	mustNoErr(t, err)
	b := rec.last().json(t)
	mustEq(t, "prefix", b["prefix"], any("dir"))
	mustEq(t, "limit", b["limit"], any(float64(5)))
	mustEq(t, "offset", b["offset"], any(float64(10)))
	mustEq(t, "search", b["search"], any("a"))
	mustEq(t, "sort", b["sortBy"].(map[string]any)["column"], any("created_at"))
	if len(l) != 2 || l[0].ID == nil || l[1].ID != nil {
		t.Fatalf("list: %+v", l)
	}
	_, err = f.List(ctx, "", nil)
	mustNoErr(t, err)
	b = rec.last().json(t)
	mustEq(t, "default limit", b["limit"], any(float64(100)))
	mustEq(t, "default sort", b["sortBy"].(map[string]any)["order"], any("asc"))
	if _, has := b["search"]; has {
		t.Fatal("empty search must be left out")
	}

	rm, err := f.Remove(ctx, "a.txt", "b.txt")
	mustNoErr(t, err)
	mustEq(t, "removed", len(rm), 1)
	mustEq(t, "remove body", string(rec.last().Body), `{"prefixes":["a.txt","b.txt"]}`)
	mustEq(t, "remove path", rec.last().Path, "/p/abc/storage/v1/object/pics")

	mustNoErr(t, f.Move(ctx, "a", "b", "other"))
	b = rec.last().json(t)
	mustEq(t, "move", rec.last().Path, "/p/abc/storage/v1/object/move")
	mustEq(t, "move bucket", b["bucketId"], any("pics"))
	mustEq(t, "move dest bucket", b["destinationBucket"], any("other"))
	mustNoErr(t, f.Copy(ctx, "a", "b", ""))
	mustEq(t, "copy", rec.last().Path, "/p/abc/storage/v1/object/copy")
	if _, has := rec.last().json(t)["destinationBucket"]; has {
		t.Fatal("empty destination bucket must be left out")
	}

	info, err := f.Info(ctx, "a.txt")
	mustNoErr(t, err)
	mustEq(t, "info size", info.Size, int64(7))
	ok, err := f.Exists(ctx, "a.txt")
	mustNoErr(t, err)
	mustEq(t, "exists", ok, true)
}

func TestSignedURLs(t *testing.T) {
	c, rec := storageClient(t, func(w http.ResponseWriter, r *http.Request, rq recorded) {
		switch {
		case strings.Contains(r.URL.Path, "/object/sign/pics/") && !strings.HasSuffix(r.URL.Path, "/pics"):
			if strings.Contains(string(rq.Body), "transform") {
				writeJSON(w, 200, map[string]any{"signedURL": "/render/image/sign/pics/a.png?token=T1"})
				return
			}
			writeJSON(w, 200, map[string]any{"signedURL": "/object/sign/pics/a.png?token=T2"})
		case strings.HasSuffix(r.URL.Path, "/object/sign/pics"):
			s := "/object/sign/pics/a.png?token=T3"
			e := "Either the object does not exist or you do not have access to it"
			writeJSON(w, 200, []any{map[string]any{"path": "a.png", "signedURL": s, "error": nil}, map[string]any{"path": "x.png", "signedURL": nil, "error": e}})
		case strings.Contains(r.URL.Path, "/object/upload/sign/"):
			writeJSON(w, 200, map[string]any{"url": "/object/upload/sign/pics/new.png?token=UP"})
		}
	})
	ctx := context.Background()
	f := c.Storage.From("pics")
	u, err := f.CreateSignedURL(ctx, "a.png", 90*time.Second, &SignedURLOptions{DownloadAs: "me.png"})
	mustNoErr(t, err)
	mustEq(t, "expires", rec.last().json(t)["expiresIn"], any(float64(90)))
	mustEq(t, "url", u, c.URL()+"/storage/v1/object/sign/pics/a.png?token=T2&download=me.png")

	u, err = f.CreateSignedURL(ctx, "a.png", time.Minute, &SignedURLOptions{Transform: &Transform{Width: 10, Resize: "fill"}})
	mustNoErr(t, err)
	mustEq(t, "transform url", u, c.URL()+"/storage/v1/render/image/sign/pics/a.png?token=T1")
	tm := rec.last().json(t)["transform"].(map[string]any)
	mustEq(t, "transform width", tm["width"], any(float64(10)))
	mustEq(t, "transform resize", tm["resize"], any("fill"))

	many, err := f.CreateSignedURLs(ctx, []string{"a.png", "x.png"}, time.Hour)
	mustNoErr(t, err)
	if len(many) != 2 || !strings.HasSuffix(many[0].SignedURL, "token=T3") || many[0].Error != "" || many[1].SignedURL != "" || many[1].Error == "" {
		t.Fatalf("many: %+v", many)
	}

	su, err := f.CreateSignedUploadURL(ctx, "new.png", true)
	mustNoErr(t, err)
	mustEq(t, "upsert header", rec.last().Header.Get("x-upsert"), "true")
	mustEq(t, "token", su.Token, "UP")
	mustEq(t, "signed upload url", su.SignedURL, c.URL()+"/storage/v1/object/upload/sign/pics/new.png?token=UP")

	rec.h = func(w http.ResponseWriter, r *http.Request, _ recorded) {
		writeJSON(w, 200, map[string]any{"Key": "pics/new.png"})
	}
	res, err := f.UploadToSignedURL(ctx, "new.png", "UP", strings.NewReader("png"), &FileOptions{ContentType: "image/png"})
	mustNoErr(t, err)
	r := rec.last()
	mustEq(t, "put", r.Method+" "+r.Path+"?"+r.Query, "PUT /p/abc/storage/v1/object/upload/sign/pics/new.png?token=UP")
	mustEq(t, "key for signed upload", r.Header.Get("Authorization"), "Bearer anon-key")
	mustEq(t, "result", res.FullPath, "pics/new.png")
}

func TestPublicURL(t *testing.T) {
	c, _ := storageClient(t, func(w http.ResponseWriter, r *http.Request, _ recorded) {})
	f := c.Storage.From("my pics")
	base := c.URL() + "/storage/v1"
	mustEq(t, "plain", f.PublicURL("dir/a b.png", nil), base+"/object/public/my%20pics/dir/a%20b.png")
	mustEq(t, "download", f.PublicURL("a.png", &PublicURLOptions{Download: true}), base+"/object/public/my%20pics/a.png?download=")
	mustEq(t, "download as", f.PublicURL("a.png", &PublicURLOptions{DownloadAs: "x y.png"}), base+"/object/public/my%20pics/a.png?download=x+y.png")
	got := f.PublicURL("a.png", &PublicURLOptions{Transform: &Transform{Width: 200, Height: 100, Resize: "cover", Quality: 60}})
	u, _ := url.Parse(got)
	mustEq(t, "render path", u.Path, "/p/abc/storage/v1/render/image/public/my pics/a.png")
	mustEq(t, "render query", u.RawQuery, "height=100&quality=60&resize=cover&width=200")
}

// tusServer is a small TUS 1.0.0 server. failPatches makes the first n PATCH requests answer 500 after storing half of the chunk.
type tusServer struct {
	mu          sync.Mutex
	length      int64
	data        []byte
	meta        map[string]string
	upsert      string
	failPatches int
	heads       int
	patches     int
}

func (s *tusServer) handler(w http.ResponseWriter, r *http.Request, rec recorded) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Tus-Resumable", "1.0.0")
	if r.Header.Get("Tus-Resumable") != "1.0.0" {
		w.WriteHeader(412)
		return
	}
	switch {
	case r.Method == http.MethodPost:
		s.length, _ = strconv.ParseInt(r.Header.Get("Upload-Length"), 10, 64)
		s.meta = map[string]string{}
		for _, kv := range strings.Split(r.Header.Get("Upload-Metadata"), ",") {
			p := strings.SplitN(kv, " ", 2)
			if len(p) == 2 {
				b, _ := base64.StdEncoding.DecodeString(p[1])
				s.meta[p[0]] = string(b)
			}
		}
		s.upsert = r.Header.Get("x-upsert")
		w.Header().Set("Location", "resumable/abc123")
		w.WriteHeader(201)
	case r.Method == http.MethodHead:
		s.heads++
		w.Header().Set("Upload-Offset", strconv.Itoa(len(s.data)))
		w.Header().Set("Upload-Length", strconv.FormatInt(s.length, 10))
		w.WriteHeader(200)
	case r.Method == http.MethodPatch:
		s.patches++
		off, _ := strconv.Atoi(r.Header.Get("Upload-Offset"))
		if off != len(s.data) {
			w.WriteHeader(409)
			return
		}
		if r.Header.Get("Content-Type") != "application/offset+octet-stream" {
			w.WriteHeader(415)
			return
		}
		if s.failPatches > 0 {
			s.failPatches--
			s.data = append(s.data, rec.Body[:len(rec.Body)/2]...)
			w.WriteHeader(500)
			return
		}
		s.data = append(s.data, rec.Body...)
		w.Header().Set("Upload-Offset", strconv.Itoa(len(s.data)))
		w.WriteHeader(204)
	}
}

func TestResumableUploadResumesAfterFailure(t *testing.T) {
	ts := &tusServer{failPatches: 1}
	c, rec := storageClient(t, ts.handler)
	data := make([]byte, 2500)
	for i := range data {
		data[i] = byte(i)
	}
	var progress []int64
	err := c.Storage.From("big").UploadResumable(context.Background(), "dir/f.bin", bytes.NewReader(data), int64(len(data)), &ResumableOptions{
		ContentType: "application/x-test", CacheControl: "60", Upsert: true, ChunkSize: 1000,
		Progress: func(sent, total int64) { progress = append(progress, sent) },
	})
	mustNoErr(t, err)
	if !bytes.Equal(ts.data, data) {
		t.Fatalf("server data differs: %d vs %d bytes", len(ts.data), len(data))
	}
	mustEq(t, "head after failure", ts.heads, 1)
	mustEq(t, "bucket meta", ts.meta["bucketName"], "big")
	mustEq(t, "object meta", ts.meta["objectName"], "dir/f.bin")
	mustEq(t, "content type meta", ts.meta["contentType"], "application/x-test")
	mustEq(t, "cache meta", ts.meta["cacheControl"], "60")
	mustEq(t, "upsert", ts.upsert, "true")
	if len(progress) == 0 || progress[len(progress)-1] != 2500 {
		t.Fatalf("progress: %v", progress)
	}
	// The PATCH went to the resolved Location.
	mustEq(t, "patch path", rec.reqs[len(rec.reqs)-1].Path, "/p/abc/storage/v1/upload/resumable/abc123")
}

func TestResumableUploadGivesUp(t *testing.T) {
	ts := &tusServer{failPatches: 100}
	c, _ := storageClient(t, ts.handler)
	err := c.Storage.From("b").UploadResumable(context.Background(), "x", bytes.NewReader(make([]byte, 100)), 100, &ResumableOptions{Retries: 2, ChunkSize: 100})
	if err == nil || !strings.Contains(err.Error(), "failed after 2 tries") {
		t.Fatalf("error: %v", err)
	}
}

func TestResumableUploadClientErrorStopsAtOnce(t *testing.T) {
	c, rec := storageClient(t, func(w http.ResponseWriter, r *http.Request, _ recorded) {
		writeJSON(w, 413, map[string]any{"statusCode": "413", "error": "Payload too large", "message": "The object exceeded the maximum allowed size"})
	})
	err := c.Storage.From("b").UploadResumable(context.Background(), "x", bytes.NewReader(make([]byte, 10)), 10, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 413 {
		t.Fatalf("error: %v", err)
	}
	mustEq(t, "requests", len(rec.reqs), 1)
}

func TestResumableEmptyFile(t *testing.T) {
	ts := &tusServer{}
	c, rec := storageClient(t, ts.handler)
	mustNoErr(t, c.Storage.From("b").UploadResumable(context.Background(), "empty", bytes.NewReader(nil), 0, nil))
	mustEq(t, "only the create call", len(rec.reqs), 1)
}
