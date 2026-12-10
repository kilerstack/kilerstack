package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/kilerstack/kilerstack/internal/buildinfo"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/kilerstack/kilerstack/internal/mcp"
	"github.com/kilerstack/kilerstack/internal/names"
)

const mcpUsage = `  kilerstack mcp [--read-only] [--allow-secrets] [--max-bytes N]
                                     MCP server on stdio for AI agents (needs KILERSTACK_URL, KILERSTACK_TOKEN)`

func init() {
	Register(Command{Name: "mcp", Usage: mcpUsage, Run: runMCP})
}

// maxBodyRead caps one answer from the server.
const maxBodyRead = 16 << 20

func runMCP(args []string) error {
	fs := newFlagSet("mcp")
	ro := fs.Bool("read-only", false, "offer and allow only tools that change nothing (also KILERSTACK_MCP_READONLY=1)")
	secrets := fs.Bool("allow-secrets", false, "let get_project_keys return service_role_key and jwt_secret, and run_sql secret cells (also KILERSTACK_MCP_ALLOW_SECRETS=1)")
	maxBytes := fs.Int("max-bytes", 0, "cap of one result in bytes (default 100000; also KILERSTACK_MCP_MAX_BYTES)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("usage:\n" + mcpUsage)
	}
	opt := mcp.Options{
		API:          &mcpAPI{},
		Version:      buildinfo.Version(),
		ReadOnly:     *ro || envBool("KILERSTACK_MCP_READONLY"),
		AllowSecrets: *secrets || envBool("KILERSTACK_MCP_ALLOW_SECRETS"),
		MaxBytes:     *maxBytes,
		Secrets:      []string{names.Getenv("KILERSTACK_TOKEN"), names.Getenv("KILERSTACK_ADMIN_PASSWORD")},
		Log:          os.Stderr,
	}
	if opt.MaxBytes == 0 {
		if n, err := strconv.Atoi(names.Getenv("KILERSTACK_MCP_MAX_BYTES")); err == nil && n > 0 {
			opt.MaxBytes = n
		}
	}
	if opt.ReadOnly {
		fmt.Fprintln(os.Stderr, "kilerstack mcp: read-only mode")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = mcp.ServeStdio(ctx, opt)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func envBool(name string) bool {
	b, _ := strconv.ParseBool(strings.TrimSpace(names.Getenv(name)))
	return b
}

// mcpAPI sends the requests of the MCP server with the CLI client: same URL
// and token settings, same login fallback for a local instance. It connects
// on the first call, so a wrong URL shows up as a tool error and not as a
// server that fails to start.
type mcpAPI struct {
	mu sync.Mutex
	c  *Client
}

func (a *mcpAPI) client() (*Client, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.c != nil {
		return a.c, nil
	}
	c, err := NewClient()
	if err != nil {
		return nil, err
	}
	a.c = c
	return c, nil
}

// Do implements mcp.API. The admin credentials go only to /api/admin/ paths:
// a gateway call (a project's own API) never carries the admin token.
func (a *mcpAPI) Do(ctx context.Context, r mcp.Request) (*mcp.Response, error) {
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	if r.Body != nil {
		rd = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, c.Base+r.Path, rd)
	if err != nil {
		return nil, err
	}
	for k, v := range r.Header {
		req.Header.Set(k, v)
	}
	if strings.HasPrefix(r.Path, "/api/admin/") {
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		if c.csrf != "" {
			req.Header.Set("X-CSRF-Token", c.csrf)
		}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach %s: %w", c.Base, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyRead))
	if err != nil {
		return nil, err
	}
	return &mcp.Response{Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Body: body}, nil
}
