package s3x

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The example of "GET Object" in the AWS Signature Version 4 documentation.
func TestSigV4KnownVector(t *testing.T) {
	now := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	got := authorization("GET", "/test.txt", "", map[string]string{
		"host":                 "examplebucket.s3.amazonaws.com",
		"range":                "bytes=0-9",
		"x-amz-content-sha256": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		"x-amz-date":           "20130524T000000Z",
	}, "us-east-1", "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", now,
		"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, " +
		"Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestPutGetHeadDelete(t *testing.T) {
	var mu sync.Mutex
	objs := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AK/") || r.Header.Get("x-amz-date") == "" {
			w.WriteHeader(403)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case "PUT":
			b, _ := io.ReadAll(r.Body)
			objs[r.URL.Path] = b
		case "GET", "HEAD":
			b, ok := objs[r.URL.Path]
			if !ok {
				w.WriteHeader(404)
				return
			}
			w.Header().Set("Content-Length", itoa(len(b)))
			if r.Method == "GET" {
				w.Write(b)
			}
		case "DELETE":
			delete(objs, r.URL.Path)
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()
	c, err := New(Config{Endpoint: srv.URL, Bucket: "bk", AccessKey: "AK", SecretKey: "SK", Prefix: "/inst/"})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "a b.dump")
	os.WriteFile(src, []byte("hello dump"), 0o600)
	ctx := context.Background()
	key := c.Key("ref/a b.dump")
	if key != "inst/ref/a b.dump" {
		t.Fatalf("key %q", key)
	}
	if err := c.Put(ctx, key, src); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Head(ctx, key); err != nil || n != 10 {
		t.Fatalf("head %d %v", n, err)
	}
	dst := filepath.Join(dir, "sub", "out")
	if err := c.Get(ctx, key, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "hello dump" {
		t.Fatalf("content %q", b)
	}
	if err := c.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Head(ctx, key); err != ErrNotFound {
		t.Fatalf("head after delete: %v", err)
	}
	if err := c.Delete(ctx, key); err != nil {
		t.Fatalf("deleting a missing object must pass: %v", err)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestNewRejectsBadEndpoint(t *testing.T) {
	for _, e := range []string{"", "ftp://x", "https://h/with/path", "host-only"} {
		if _, err := New(Config{Endpoint: e}); err == nil {
			t.Errorf("%q must be refused", e)
		}
	}
}
