package kilerstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Version is the version of this library. It goes into the User-Agent header.
const Version = "0.1.0"

// Client talks to one kilerstack project. Create it with NewClient.
// A Client is safe for use from many goroutines.
type Client struct {
	baseURL string
	key     string
	httpc   *http.Client
	headers http.Header
	schema  string
	ua      string

	Auth      *Auth
	Storage   *Storage
	Functions *Functions
	Realtime  *Realtime
}

type config struct {
	httpc       *http.Client
	headers     http.Header
	schema      string
	store       SessionStorage
	autoRefresh bool
	heartbeat   time.Duration
	rtTimeout   time.Duration
	rtBackoff   []time.Duration
}

// Option changes how NewClient builds the client.
type Option func(*config)

// WithHTTPClient sets the HTTP client for all REST-like calls. The default has a 60 second timeout.
func WithHTTPClient(h *http.Client) Option { return func(c *config) { c.httpc = h } }

// WithHeader adds a header to every request.
func WithHeader(key, value string) Option {
	return func(c *config) { c.headers.Set(key, value) }
}

// WithSchema sets the default Postgres schema for REST calls (default: the project's first exposed schema).
func WithSchema(name string) Option { return func(c *config) { c.schema = name } }

// WithSessionStorage sets where the session lives. The default keeps it in memory.
func WithSessionStorage(s SessionStorage) Option { return func(c *config) { c.store = s } }

// WithAutoRefresh turns the automatic token refresh on or off (default on).
// When it is off, the client never refreshes by itself: call Auth.RefreshSession.
func WithAutoRefresh(on bool) Option { return func(c *config) { c.autoRefresh = on } }

// WithRealtimeHeartbeat sets the Realtime heartbeat interval (default 25 seconds).
func WithRealtimeHeartbeat(d time.Duration) Option { return func(c *config) { c.heartbeat = d } }

// WithRealtimeTimeout sets how long Subscribe and Send wait for the server (default 10 seconds).
func WithRealtimeTimeout(d time.Duration) Option { return func(c *config) { c.rtTimeout = d } }

// WithRealtimeReconnectBackoff sets the waits between reconnect tries. The last value repeats.
func WithRealtimeReconnectBackoff(d ...time.Duration) Option {
	return func(c *config) { c.rtBackoff = d }
}

// NewClient returns a client for the project at projectURL.
//
// projectURL is the project address: "https://<host>/p/<ref>" (path mode) or
// "https://<ref>.<base-domain>" (host mode). key is the anon key, or the service_role key on a server.
func NewClient(projectURL, key string, opts ...Option) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(projectURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("kilerstack: the project URL must start with http:// or https://")
	}
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("kilerstack: the key is empty")
	}
	cfg := &config{headers: http.Header{}, autoRefresh: true, heartbeat: 25 * time.Second, rtTimeout: 10 * time.Second,
		rtBackoff: []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second}}
	for _, o := range opts {
		o(cfg)
	}
	if cfg.httpc == nil {
		cfg.httpc = &http.Client{Timeout: 60 * time.Second}
	}
	if cfg.store == nil {
		cfg.store = NewMemoryStorage()
	}
	c := &Client{
		baseURL: strings.TrimRight(u.String(), "/"),
		key:     strings.TrimSpace(key),
		httpc:   cfg.httpc,
		headers: cfg.headers,
		schema:  cfg.schema,
		ua:      "kilerstack-go/" + Version,
	}
	c.Auth = newAuth(c, cfg.store, cfg.autoRefresh)
	c.Storage = &Storage{c: c}
	c.Functions = &Functions{c: c}
	c.Realtime = newRealtime(c, cfg)
	c.Auth.onToken = c.Realtime.SetAuth
	return c, nil
}

// URL returns the project URL the client uses.
func (c *Client) URL() string { return c.baseURL }

// Close stops background work: the token refresh timer and the Realtime socket.
func (c *Client) Close() error {
	c.Auth.stop()
	return c.Realtime.Disconnect()
}

// bearer returns the token for the Authorization header: the user's access token, else the key.
func (c *Client) bearer(ctx context.Context) string {
	if t := c.Auth.accessToken(ctx); t != "" {
		return t
	}
	return c.key
}

// newRequest builds a request with the headers every service needs.
func (c *Client) newRequest(ctx context.Context, method, u string, body io.Reader, token string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	for k, v := range c.headers {
		req.Header[k] = append([]string(nil), v...)
	}
	req.Header.Set("apikey", c.key)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("X-Client-Info", c.ua)
	return req, nil
}

// do sends req. A status of 400 or more becomes an *APIError.
func (c *Client) do(req *http.Request, service string) (*http.Response, error) {
	res, err := c.httpc.Do(req)
	if err != nil {
		return nil, cleanNetErr(err)
	}
	if res.StatusCode >= 400 {
		defer res.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		return nil, parseAPIError(service, res.StatusCode, b)
	}
	return res, nil
}

// doJSON sends in as JSON (when not nil) and decodes the answer into out (when not nil).
// It returns the response headers.
func (c *Client) doJSON(ctx context.Context, service, method, u string, token string, in, out any, extra http.Header) (http.Header, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("kilerstack: encode request: %w", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := c.newRequest(ctx, method, u, body, token)
	if err != nil {
		return nil, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range extra {
		req.Header[k] = v
	}
	res, err := c.do(req, service)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return res.Header, nil
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return res.Header, nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return nil, fmt.Errorf("kilerstack %s: decode answer: %w", service, err)
	}
	return res.Header, nil
}

// escapePath escapes each segment of an object path and keeps the slashes.
func escapePath(p string) string {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}
