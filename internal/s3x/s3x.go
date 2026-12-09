// Package s3x is a small S3-compatible client (AWS Signature V4) for what kilerstack needs:
// put, get, head and delete of whole objects. It works with Cloudflare R2, MinIO, AWS S3 and
// other S3 APIs, uses path-style URLs and only the standard library.
//
// Uploads send the body with Content-Length and an unsigned payload hash, which every
// S3 API accepts over HTTPS (and over plain HTTP for a local test server).
package s3x

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"time"
)

// Config selects the bucket.
type Config struct {
	Endpoint  string // https://<account>.r2.cloudflarestorage.com, https://s3.amazonaws.com, http://127.0.0.1:9000
	Region    string // "auto" for R2, "us-east-1" for MinIO
	Bucket    string
	AccessKey string
	SecretKey string
	Prefix    string // key prefix, no leading or trailing slash

	// HeaderTimeout is how long to wait for the answer once the request is sent. Default 60 s.
	HeaderTimeout time.Duration
}

// Valid reports whether every field that is required is set.
func (c Config) Valid() bool {
	return c.Endpoint != "" && c.Bucket != "" && c.AccessKey != "" && c.SecretKey != ""
}

// Client talks to one bucket.
type Client struct {
	cfg  Config
	http *http.Client
}

// New returns a client. The endpoint must be an http(s) URL without a path.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(cfg.Endpoint, "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("s3 endpoint %q: use http(s)://host[:port] without a path", cfg.Endpoint)
	}
	if cfg.Region == "" {
		cfg.Region = "auto"
	}
	cfg.Endpoint = u.Scheme + "://" + u.Host
	cfg.Prefix = strings.Trim(cfg.Prefix, "/")
	if cfg.HeaderTimeout <= 0 {
		cfg.HeaderTimeout = 60 * time.Second
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: cfg.HeaderTimeout,
		IdleConnTimeout:       30 * time.Second,
	}
	return &Client{cfg: cfg, http: &http.Client{Transport: tr}}, nil
}

// Key joins the prefix and a relative key.
func (c *Client) Key(rel string) string {
	rel = strings.TrimLeft(rel, "/")
	if c.cfg.Prefix == "" {
		return rel
	}
	return c.cfg.Prefix + "/" + rel
}

func (c *Client) objectURL(key string) (*url.URL, string) {
	p := "/" + c.cfg.Bucket + "/" + key
	u, _ := url.Parse(c.cfg.Endpoint)
	u.Path = p
	return u, uriEncode(p, false)
}

// ErrNotFound is returned for a missing object.
var ErrNotFound = errors.New("s3: object not found")

// Put uploads a local file to key.
func (c *Client) Put(ctx context.Context, key, file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	// A slow link still finishes: 10 minutes plus the time at 200 KiB/s.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute+time.Duration(st.Size()/(200<<10))*time.Second)
	defer cancel()
	resp, err := c.do(ctx, http.MethodPut, key, f, st.Size())
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return statusErr(resp, "put "+key)
}

// Get downloads key to a local file. The file appears only after a complete download.
func (c *Client) Get(ctx context.Context, key, dest string) error {
	resp, err := c.do(ctx, http.MethodGet, key, nil, 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if err := statusErr(resp, "get "+key); err != nil {
		return err
	}
	if err := os.MkdirAll(path.Dir(dest), 0o700); err != nil {
		return err
	}
	tmp := dest + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && resp.ContentLength >= 0 && n != resp.ContentLength {
		err = fmt.Errorf("get %s: got %d bytes, expected %d", key, n, resp.ContentLength)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dest)
}

// Head returns the size of an object, or ErrNotFound.
func (c *Client) Head(ctx context.Context, key string) (int64, error) {
	resp, err := c.do(ctx, http.MethodHead, key, nil, 0)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return 0, ErrNotFound
	}
	if err := statusErr(resp, "head "+key); err != nil {
		return 0, err
	}
	return resp.ContentLength, nil
}

// Delete removes an object. A missing object is not an error.
func (c *Client) Delete(ctx context.Context, key string) error {
	resp, err := c.do(ctx, http.MethodDelete, key, nil, 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return statusErr(resp, "delete "+key)
}

func statusErr(resp *http.Response, what string) error {
	if resp.StatusCode/100 == 2 {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	msg := strings.Join(strings.Fields(string(b)), " ")
	return fmt.Errorf("s3 %s: %s %s", what, resp.Status, msg)
}

const unsignedPayload = "UNSIGNED-PAYLOAD"

func (c *Client) do(ctx context.Context, method, key string, body io.Reader, size int64) (*http.Response, error) {
	u, canonURI := c.objectURL(key)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.URL.RawPath = canonURI
	if body != nil {
		req.ContentLength = size
	}
	now := time.Now().UTC()
	req.Header.Set("x-amz-date", now.Format("20060102T150405Z"))
	req.Header.Set("x-amz-content-sha256", unsignedPayload)
	signRequest(req, canonURI, c.cfg.Region, c.cfg.AccessKey, c.cfg.SecretKey, now, unsignedPayload)
	return c.http.Do(req)
}

// signRequest adds the Authorization header. It signs host, x-amz-date and x-amz-content-sha256.
func signRequest(req *http.Request, canonURI, region, ak, sk string, now time.Time, payloadHash string) {
	h := map[string]string{
		"host":                 req.URL.Host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           now.Format("20060102T150405Z"),
	}
	req.Header.Set("Authorization", authorization(req.Method, canonURI, req.URL.RawQuery, h, region, ak, sk, now, payloadHash))
}

// authorization builds the SigV4 Authorization header value. Header names must be lower case.
func authorization(method, canonURI, rawQuery string, headers map[string]string, region, ak, sk string, now time.Time, payloadHash string) string {
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, k := range names {
		ch.WriteString(k + ":" + strings.TrimSpace(headers[k]) + "\n")
	}
	signed := strings.Join(names, ";")
	canon := strings.Join([]string{method, canonURI, canonQuery(rawQuery), ch.String(), signed, payloadHash}, "\n")
	date := now.Format("20060102")
	scope := date + "/" + region + "/s3/aws4_request"
	sts := "AWS4-HMAC-SHA256\n" + now.Format("20060102T150405Z") + "\n" + scope + "\n" + hexSHA(canon)
	k := hmacSHA([]byte("AWS4"+sk), date)
	k = hmacSHA(k, region)
	k = hmacSHA(k, "s3")
	k = hmacSHA(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA(k, sts))
	return "AWS4-HMAC-SHA256 Credential=" + ak + "/" + scope + ", SignedHeaders=" + signed + ", Signature=" + sig
}

func canonQuery(raw string) string {
	if raw == "" {
		return ""
	}
	q, _ := url.ParseQuery(raw)
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := q[k]
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	return strings.Join(parts, "&")
}

func hexSHA(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func hmacSHA(key []byte, msg string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

// uriEncode percent-encodes like AWS: unreserved characters stay, "/" stays unless encodeSlash.
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// Check proves that the settings work: it writes a small object, reads it back and deletes it.
// It returns a short description of the first step that failed.
func (c *Client) Check(ctx context.Context) error {
	dir, err := os.MkdirTemp("", "ks-s3check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	want := fmt.Sprintf("kilerstack check %d", time.Now().UnixNano())
	src := path.Join(dir, "probe")
	if err := os.WriteFile(src, []byte(want), 0o600); err != nil {
		return err
	}
	key := c.Key("kilerstack-check/" + path.Base(dir))
	if err := c.Put(ctx, key, src); err != nil {
		return fmt.Errorf("write failed (check endpoint, bucket and keys): %w", err)
	}
	defer c.Delete(context.WithoutCancel(ctx), key)
	dst := path.Join(dir, "back")
	if err := c.Get(ctx, key, dst); err != nil {
		return fmt.Errorf("read failed: %w", err)
	}
	if b, _ := os.ReadFile(dst); string(b) != want {
		return errors.New("read back different data")
	}
	if err := c.Delete(ctx, key); err != nil {
		return fmt.Errorf("delete failed (the key needs delete rights for retention): %w", err)
	}
	return nil
}
