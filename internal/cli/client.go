package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/names"
)

// Client calls /api/admin/* of a kilerstack server.
//
// Settings: KILERSTACK_URL (server origin) and KILERSTACK_TOKEN (admin token,
// "kilerstack token create <name>" or the panel). For a local instance the
// client falls back to http://127.0.0.1:<first port of KILERSTACK_PORT_RANGE>
// and, with no token, logs in with KILERSTACK_ADMIN_PASSWORD or the password
// file in KILERSTACK_DATA_DIR.
type Client struct {
	Base  string
	token string
	csrf  string
	hc    *http.Client
}

// NewClient reads the environment.
func NewClient() (*Client, error) {
	c := &Client{hc: &http.Client{Timeout: 0}, token: strings.TrimSpace(names.Getenv("KILERSTACK_TOKEN"))}
	c.Base = strings.TrimRight(strings.TrimSpace(names.Getenv("KILERSTACK_URL")), "/")
	var cfg *config.Config
	if c.Base == "" || c.token == "" {
		var err error
		if cfg, err = config.Load(); err != nil {
			return nil, err
		}
	}
	if c.Base == "" {
		host, port, _ := net.SplitHostPort(cfg.Listen)
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		c.Base = "http://" + net.JoinHostPort(host, port)
	}
	if c.token != "" {
		return c, nil
	}
	pw := names.Getenv("KILERSTACK_ADMIN_PASSWORD")
	if pw == "" {
		if b, err := os.ReadFile(filepath.Join(cfg.DataDir, ".admin_password")); err == nil {
			pw = strings.TrimSpace(string(b))
		}
	}
	if pw == "" {
		return nil, errors.New("KILERSTACK_TOKEN is not set (create one with: kilerstack token create <name>)")
	}
	if err := c.login(pw); err != nil {
		return nil, err
	}
	return c, nil
}

// login opens a session (local fallback without a token).
func (c *Client) login(password string) error {
	jar, _ := cookiejar.New(nil)
	c.hc.Jar = jar
	body, _ := json.Marshal(map[string]string{"password": password})
	resp, err := c.hc.Post(c.Base+"/api/admin/login", "application/json", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("cannot reach %s: %w", c.Base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("admin login failed (%d)", resp.StatusCode)
	}
	var out struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return err
	}
	c.csrf = out.CSRF
	return nil
}

// Error is an API error.
type Error struct {
	Status  int
	Message string
	Body    []byte
}

func (e *Error) Error() string { return fmt.Sprintf("server answered %d: %s", e.Status, e.Message) }

func (c *Client) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+"/api/admin"+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach %s: %w", c.Base, err)
	}
	return resp, nil
}

// Do sends a request and decodes a JSON answer into out (may be nil). A
// status >= 400 returns *Error; the body is also decoded into out when it is
// JSON, so a caller can read a report that came with a 422.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	resp, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if out != nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, out)
	}
	if resp.StatusCode >= 400 {
		var m struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &m)
		if m.Message == "" {
			m.Message = strings.TrimSpace(string(raw))
		}
		return &Error{Status: resp.StatusCode, Message: m.Message, Body: raw}
	}
	return nil
}

// PostRaw sends a binary body (for example a tar.gz) and decodes a JSON answer into out.
func (c *Client) PostRaw(ctx context.Context, path, contentType string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+"/api/admin"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach %s: %w", c.Base, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if out != nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, out)
	}
	if resp.StatusCode >= 400 {
		var m struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &m)
		if m.Message == "" {
			m.Message = strings.TrimSpace(string(raw))
		}
		return &Error{Status: resp.StatusCode, Message: m.Message, Body: raw}
	}
	return nil
}

// Download saves a response body to a file.
func (c *Client) Download(ctx context.Context, path, dest string) (int64, error) {
	resp, err := c.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return 0, &Error{Status: resp.StatusCode, Message: strings.TrimSpace(string(b))}
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// parseFlags parses flags that may come before or after positional arguments.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func esc(s string) string { return url.PathEscape(s) }

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func newCtx(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}
