package pgnet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits for one request. Tests may change them.
const (
	DefaultMaxResponse = 1 << 20 // bytes of response body kept
	MaxRequestBody     = 4 << 20 // bytes of request body sent
	MinTimeout         = 1 * time.Millisecond
	MaxTimeout         = 60 * time.Second
	maxRedirects       = 5
	maxHeaderBytes     = 64 << 10
)

// Request is one row of net.http_request_queue.
type Request struct {
	ID        int64
	Method    string
	URL       string
	Headers   json.RawMessage // jsonb object or null
	Body      []byte
	TimeoutMS int
}

// Response is what goes into net._http_response.
type Response struct {
	StatusCode  *int
	ContentType *string
	Headers     map[string]string
	Content     *string
	TimedOut    bool
	ErrorMsg    *string
	Duration    time.Duration
}

// Client sends queued requests for one project.
type Client struct {
	Policy      *Policy
	MaxResponse int
	http        *http.Client
}

// NewClient builds a client. lookup resolves host names (nil = system DNS).
func NewClient(p *Policy, maxResponse int, lookup lookupFunc) *Client {
	if maxResponse <= 0 {
		maxResponse = DefaultMaxResponse
	}
	if lookup == nil {
		lookup = systemLookup
	}
	tr := &http.Transport{
		Proxy:                  nil, // never use HTTP(S)_PROXY from the environment
		DialContext:            dialer(lookup),
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  0, // the request deadline covers it
		MaxResponseHeaderBytes: maxHeaderBytes,
		DisableKeepAlives:      true,
		ForceAttemptHTTP2:      false,
	}
	return &Client{
		Policy:      p,
		MaxResponse: maxResponse,
		http: &http.Client{
			Transport: tr,
			// Redirects are followed by hand so that every hop passes the policy.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Close drops idle connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// Do sends the request and always returns a Response; failures are in ErrorMsg.
func (c *Client) Do(ctx context.Context, r Request) *Response {
	start := time.Now()
	res := c.do(ctx, r)
	res.Duration = time.Since(start)
	return res
}

func errResp(format string, a ...any) *Response {
	s := fmt.Sprintf(format, a...)
	return &Response{ErrorMsg: &s}
}

func (c *Client) do(ctx context.Context, r Request) *Response {
	timeout := time.Duration(r.TimeoutMS) * time.Millisecond
	if timeout < MinTimeout {
		timeout = MinTimeout
	}
	if timeout > MaxTimeout {
		timeout = MaxTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	method := strings.ToUpper(r.Method)
	if method != "GET" && method != "POST" && method != "DELETE" {
		return errResp("unsupported method %q", r.Method)
	}
	if len(r.Body) > MaxRequestBody {
		return errResp("request body exceeds %d bytes", MaxRequestBody)
	}
	hdr, err := parseHeaders(r.Headers)
	if err != nil {
		return errResp("invalid headers: %v", err)
	}
	u, err := url.Parse(r.URL)
	if err != nil {
		return errResp("invalid URL: %v", err)
	}

	for hop := 0; ; hop++ {
		plan, err := c.Policy.Resolve(u)
		if err != nil {
			return errResp("%v", err)
		}
		var body io.Reader
		if len(r.Body) > 0 && (method == "POST" || method == "DELETE") {
			body = bytes.NewReader(r.Body)
		}
		hctx := context.WithValue(ctx, planKey{}, plan)
		req, err := http.NewRequestWithContext(hctx, method, plan.URL.String(), body)
		if err != nil {
			return errResp("invalid URL: %v", err)
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		if plan.Host != "" {
			req.Host = plan.Host
		}
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", "pg_net/0.20.4 (kilerstack)")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return transportError(ctx, err)
		}
		if isRedirect(resp.StatusCode) {
			loc := resp.Header.Get("Location")
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if loc == "" || hop >= maxRedirects {
				if loc == "" {
					return errResp("redirect without Location header")
				}
				return errResp("too many redirects")
			}
			next, err := u.Parse(loc)
			if err != nil {
				return errResp("invalid redirect location: %v", err)
			}
			prev := u
			u = next
			if resp.StatusCode == http.StatusSeeOther || ((resp.StatusCode == 301 || resp.StatusCode == 302) && method == "POST") {
				if method != "GET" {
					method, r.Body = "GET", nil
				}
			}
			// Do not pass credentials to another host.
			if !strings.EqualFold(next.Host, prev.Host) {
				delete(hdr, "Authorization")
				delete(hdr, "Cookie")
				delete(hdr, "Apikey")
			}
			continue
		}
		return c.readResponse(ctx, resp)
	}
}

func isRedirect(code int) bool {
	switch code {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}

func (c *Client) readResponse(ctx context.Context, resp *http.Response) *Response {
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(c.MaxResponse)+1))
	if err != nil {
		return transportError(ctx, err)
	}
	status := resp.StatusCode
	out := &Response{StatusCode: &status, Headers: map[string]string{}}
	for k, vs := range resp.Header {
		out.Headers[k] = strings.Join(vs, ", ")
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		out.ContentType = &ct
	}
	if len(data) > c.MaxResponse {
		msg := fmt.Sprintf("response body exceeds %d bytes", c.MaxResponse)
		out.ErrorMsg = &msg
		return out
	}
	s := textOf(data)
	out.Content = &s
	return out
}

// textOf makes a body safe for a text column: valid UTF-8 and no NUL bytes.
func textOf(b []byte) string {
	s := string(b)
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	return s
}

func transportError(ctx context.Context, err error) *Response {
	var ne net.Error
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &ne) && ne.Timeout()):
		s := "Timeout was reached"
		return &Response{TimedOut: true, ErrorMsg: &s}
	case errors.Is(ctx.Err(), context.Canceled):
		return errResp("request cancelled because kilerstack is stopping")
	case errors.Is(err, ErrBlocked):
		return errResp("blocked by kilerstack: %v", ErrBlocked)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	msg := err.Error()
	if strings.Contains(msg, "could not resolve host") {
		return errResp("Could not resolve host")
	}
	if strings.Contains(msg, "connection refused") {
		return errResp("Couldn't connect to server")
	}
	return errResp("%s", msg)
}

// parseHeaders reads the jsonb headers column. Non-string values become text.
// Host and hop-by-hop headers are dropped.
func parseHeaders(raw json.RawMessage) (map[string]string, error) {
	out := map[string]string{}
	if len(raw) == 0 || string(raw) == "null" {
		return out, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, errors.New("not a JSON object")
	}
	for k, v := range m {
		if !validHeaderName(k) {
			return nil, fmt.Errorf("bad header name %q", k)
		}
		var s string
		switch t := v.(type) {
		case string:
			s = t
		case nil:
			continue
		default:
			b, _ := json.Marshal(t)
			s = string(b)
		}
		if strings.ContainsAny(s, "\r\n\x00") {
			return nil, fmt.Errorf("bad value for header %q", k)
		}
		switch strings.ToLower(k) {
		case "host", "content-length", "transfer-encoding", "connection", "upgrade", "te", "trailer", "proxy-authorization":
			continue
		}
		out[http.CanonicalHeaderKey(k)] = s
	}
	return out, nil
}

func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", c):
		default:
			return false
		}
	}
	return true
}
