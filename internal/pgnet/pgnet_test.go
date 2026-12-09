package pgnet

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kilerstack/kilerstack/internal/config"
)

func TestIsBlockedIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.1.2.3", "10.1.2.3", "172.16.0.1", "172.31.255.254", "192.168.1.1", "169.254.169.254",
		"100.64.0.1", "0.0.0.0", "224.0.0.1", "255.255.255.255", "::1", "::", "fe80::1", "fc00::1", "fd12::1",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::7f00:1", "2002:7f00:1::1", "2002:a9fe:a9fe::1", "192.0.2.5",
	}
	for _, s := range blocked {
		if !IsBlockedIP(netip.MustParseAddr(s)) {
			t.Errorf("%s should be blocked", s)
		}
	}
	allowed := []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "172.32.0.1", "172.15.255.255", "2606:4700:4700::1111", "100.63.0.1"}
	for _, s := range allowed {
		if IsBlockedIP(netip.MustParseAddr(s)) {
			t.Errorf("%s should be allowed", s)
		}
	}
}

func testCfg(baseDomain string) *config.Config {
	return &config.Config{Instance: "t", Listen: "127.0.0.1:38000", BaseDomain: baseDomain, URLScheme: "https",
		InternalURL: "http://host.docker.internal:38000"}
}

func TestPolicyResolve(t *testing.T) {
	pathMode := NewPolicy(testCfg(""), "abcd", "", "10.9.9.9:8080")
	hostMode := NewPolicy(testCfg("base.example.com"), "abcd", "", "")

	cases := []struct {
		name      string
		p         *Policy
		url       string
		wantErr   bool
		wantAllow string // AllowDial
		wantURL   string
		wantHost  string
	}{
		{"public", pathMode, "https://api.example.com/x", false, "", "https://api.example.com/x", ""},
		{"own path mode", pathMode, "http://127.0.0.1:38000/p/abcd/rest/v1/x?a=1", false, "127.0.0.1:38000",
			"http://127.0.0.1:38000/p/abcd/rest/v1/x?a=1", "127.0.0.1:38000"},
		{"own path root", pathMode, "http://127.0.0.1:38000/p/abcd", false, "127.0.0.1:38000", "http://127.0.0.1:38000/p/abcd", "127.0.0.1:38000"},
		{"own path mode next to host mode", hostMode, "http://127.0.0.1:38000/p/abcd/rest/v1/x", false, "127.0.0.1:38000",
			"http://127.0.0.1:38000/p/abcd/rest/v1/x", "127.0.0.1:38000"},
		{"other project path", pathMode, "http://127.0.0.1:38000/p/other/rest/v1/x", false, "", "http://127.0.0.1:38000/p/other/rest/v1/x", ""},
		{"prefix lookalike", pathMode, "http://127.0.0.1:38000/p/abcdef/x", false, "", "http://127.0.0.1:38000/p/abcdef/x", ""},
		{"admin api", pathMode, "http://127.0.0.1:38000/api/admin/projects", false, "", "http://127.0.0.1:38000/api/admin/projects", ""},
		{"dot dot", pathMode, "http://127.0.0.1:38000/p/abcd/../other", false, "", "http://127.0.0.1:38000/p/abcd/../other", ""},
		{"encoded dot dot", pathMode, "http://127.0.0.1:38000/p/abcd/%2e%2e/api/admin", false, "", "http://127.0.0.1:38000/p/abcd/%2e%2e/api/admin", ""},
		{"internal url", pathMode, "http://host.docker.internal:38000/p/abcd/functions/v1/f", false, "127.0.0.1:38000",
			"http://127.0.0.1:38000/p/abcd/functions/v1/f", "host.docker.internal:38000"},
		{"operator allow", pathMode, "http://10.9.9.9:8080/hook", false, "10.9.9.9:8080", "http://10.9.9.9:8080/hook", ""},
		{"operator allow wrong port", pathMode, "http://10.9.9.9:9090/hook", false, "", "http://10.9.9.9:9090/hook", ""},
		{"host mode own", hostMode, "https://abcd.base.example.com/functions/v1/f", false, "127.0.0.1:38000",
			"http://127.0.0.1:38000/functions/v1/f", "abcd.base.example.com"},
		{"host mode other project", hostMode, "https://zzzz.base.example.com/functions/v1/f", false, "", "https://zzzz.base.example.com/functions/v1/f", ""},
		{"bad scheme", pathMode, "file:///etc/passwd", true, "", "", ""},
		{"ftp", pathMode, "ftp://example.com/x", true, "", "", ""},
		{"no host", pathMode, "http:///x", true, "", "", ""},
	}
	for _, c := range cases {
		u, err := url.Parse(c.url)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		plan, err := c.p.Resolve(u)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", c.name, err, c.wantErr)
			continue
		}
		if err != nil {
			continue
		}
		if plan.AllowDial != c.wantAllow || plan.URL.String() != c.wantURL || plan.Host != c.wantHost {
			t.Errorf("%s: got allow=%q url=%q host=%q; want allow=%q url=%q host=%q", c.name,
				plan.AllowDial, plan.URL, plan.Host, c.wantAllow, c.wantURL, c.wantHost)
		}
	}
}

// gatewayStub plays the kilerstack gateway: it records Host and path.
func gatewayStub(t *testing.T, listen *string) (*httptest.Server, *[]string) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Host+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	*listen = strings.TrimPrefix(srv.URL, "http://")
	return srv, &seen
}

func clientFor(t *testing.T, cfg *config.Config, extra string, maxResp int) *Client {
	c := NewClient(NewPolicy(cfg, "abcd", "", extra), maxResp, func(ctx context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "evil.example.com":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return nil, context.DeadlineExceeded
	})
	t.Cleanup(c.Close)
	return c
}

func TestClientBlocksInternal(t *testing.T) {
	var listen string
	srv, seen := gatewayStub(t, &listen) // listens on 127.0.0.1:<port>
	_ = srv
	cfg := testCfg("")
	cfg.Listen = "127.0.0.1:1" // the project URL points elsewhere than the stub
	c := clientFor(t, cfg, "", 0)

	for _, target := range []string{
		srv.URL + "/x",                    // loopback, not the project's own URL
		"http://127.0.0.1:1/api/admin/x",  // gateway address, outside /p/<ref>/
		"http://evil.example.com:80/x",    // name that resolves to loopback
		"http://[::1]:80/x",               // loopback IPv6
		"http://169.254.169.254/latest/x", // cloud metadata
		"http://10.0.0.5/x",
		"http://192.168.1.1/x",
		"http://172.17.0.1/x", // docker bridge
		"http://0.0.0.0:8080/x",
	} {
		res := c.Do(context.Background(), Request{ID: 1, Method: "GET", URL: target, TimeoutMS: 2000})
		if res.ErrorMsg == nil || res.StatusCode != nil {
			t.Errorf("%s: want blocked, got %+v", target, res)
			continue
		}
		if !strings.Contains(*res.ErrorMsg, "not allowed") && !strings.Contains(*res.ErrorMsg, "Timeout") {
			t.Errorf("%s: error %q", target, *res.ErrorMsg)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("stub received requests: %v", *seen)
	}
}

func TestClientOwnURLReachesGateway(t *testing.T) {
	var listen string
	_, seen := gatewayStub(t, &listen)
	cfg := testCfg("")
	cfg.Listen = listen
	cfg.PublicURL = "http://" + listen
	c := clientFor(t, cfg, "", 0)

	res := c.Do(context.Background(), Request{ID: 1, Method: "POST", URL: "http://" + listen + "/p/abcd/rest/v1/rpc/f",
		Headers: []byte(`{"apikey":"k","Content-Type":"application/json"}`), Body: []byte(`{}`), TimeoutMS: 2000})
	if res.ErrorMsg != nil || res.StatusCode == nil || *res.StatusCode != 200 {
		t.Fatalf("got %+v err=%v", res, res.ErrorMsg)
	}
	if res.Content == nil || *res.Content != `{"ok":true}` || res.ContentType == nil || *res.ContentType != "application/json" {
		t.Fatalf("content %+v", res)
	}
	if len(*seen) != 1 || (*seen)[0] != listen+"/p/abcd/rest/v1/rpc/f" {
		t.Fatalf("seen %v", *seen)
	}
}

func TestClientHostModeRewrite(t *testing.T) {
	var listen string
	_, seen := gatewayStub(t, &listen)
	cfg := testCfg("gb.test")
	cfg.Listen = listen
	c := clientFor(t, cfg, "", 0)
	// https://abcd.gb.test does not resolve; the policy sends it to the gateway with the Host header.
	res := c.Do(context.Background(), Request{ID: 1, Method: "GET", URL: "https://abcd.gb.test/functions/v1/f?x=1", TimeoutMS: 2000})
	if res.ErrorMsg != nil || *res.StatusCode != 200 {
		t.Fatalf("got %+v err=%v", res, res.ErrorMsg)
	}
	if len(*seen) != 1 || (*seen)[0] != "abcd.gb.test/functions/v1/f?x=1" {
		t.Fatalf("seen %v", *seen)
	}
}

func TestClientRedirectIsChecked(t *testing.T) {
	var listen string
	_, seen := gatewayStub(t, &listen)
	cfg := testCfg("")
	cfg.Listen = "127.0.0.1:1"
	cfg.PublicURL = "http://127.0.0.1:1"
	// The operator allows only the "public" redirector (the stub), which sends the client to loopback.
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
	}))
	defer redirector.Close()
	c := clientFor(t, cfg, strings.TrimPrefix(redirector.URL, "http://"), 0)
	res := c.Do(context.Background(), Request{ID: 1, Method: "GET", URL: redirector.URL + "/go", TimeoutMS: 2000})
	if res.ErrorMsg == nil || !strings.Contains(*res.ErrorMsg, "not allowed") {
		t.Fatalf("want blocked redirect, got %+v", res)
	}
	if len(*seen) != 0 {
		t.Fatalf("stub got requests: %v", *seen)
	}
}

func TestClientLimits(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			select {
			case <-time.After(3 * time.Second):
			case <-r.Context().Done():
			}
		case "/big":
			_, _ = w.Write([]byte(strings.Repeat("x", 5000)))
		case "/bin":
			_, _ = w.Write([]byte{'a', 0, 0xff, 'b'})
		case "/echo":
			b := make([]byte, 100)
			n, _ := r.Body.Read(b)
			w.Header().Set("X-Method", r.Method)
			w.Header().Set("X-Auth", r.Header.Get("Authorization"))
			_, _ = w.Write(b[:n])
		}
	}))
	defer slow.Close()
	hostPort := strings.TrimPrefix(slow.URL, "http://")
	c := clientFor(t, testCfg(""), hostPort, 1000)

	// timeout
	res := c.Do(context.Background(), Request{ID: 1, Method: "GET", URL: slow.URL + "/slow", TimeoutMS: 150})
	if !res.TimedOut || res.ErrorMsg == nil || *res.ErrorMsg != "Timeout was reached" {
		t.Errorf("timeout: %+v", res)
	}
	if res.Duration > 2*time.Second {
		t.Errorf("timeout took %s", res.Duration)
	}
	// response too large
	res = c.Do(context.Background(), Request{ID: 2, Method: "GET", URL: slow.URL + "/big", TimeoutMS: 2000})
	if res.ErrorMsg == nil || !strings.Contains(*res.ErrorMsg, "exceeds 1000 bytes") || res.Content != nil || *res.StatusCode != 200 {
		t.Errorf("big: %+v", res)
	}
	// binary body becomes valid text
	res = c.Do(context.Background(), Request{ID: 3, Method: "GET", URL: slow.URL + "/bin", TimeoutMS: 2000})
	if res.Content == nil || *res.Content != "a�b" {
		t.Errorf("bin: %+v", res.Content)
	}
	// POST body and headers go through; Host and Content-Length from the caller are ignored
	res = c.Do(context.Background(), Request{ID: 4, Method: "POST", URL: slow.URL + "/echo", TimeoutMS: 2000,
		Headers: []byte(`{"Authorization":"Bearer t","Host":"evil.example","Content-Length":"1"}`), Body: []byte("hello")})
	if res.ErrorMsg != nil || *res.Content != "hello" || res.Headers["X-Method"] != "POST" || res.Headers["X-Auth"] != "Bearer t" {
		t.Errorf("echo: %+v", res)
	}
	// request body too large
	res = c.Do(context.Background(), Request{ID: 5, Method: "POST", URL: slow.URL + "/echo", TimeoutMS: 2000,
		Body: make([]byte, MaxRequestBody+1)})
	if res.ErrorMsg == nil || !strings.Contains(*res.ErrorMsg, "request body exceeds") {
		t.Errorf("big request: %+v", res)
	}
	// bad input
	for _, r := range []Request{
		{Method: "PUT", URL: slow.URL},
		{Method: "GET", URL: "http://%zz"},
		{Method: "GET", URL: slow.URL, Headers: []byte(`{"bad name":"x"}`)},
		{Method: "GET", URL: slow.URL, Headers: []byte(`{"X":"a\r\nInjected: 1"}`)},
		{Method: "GET", URL: slow.URL, Headers: []byte(`[1]`)},
	} {
		r.TimeoutMS = 500
		if res := c.Do(context.Background(), r); res.ErrorMsg == nil {
			t.Errorf("want error for %+v", r)
		}
	}
}
