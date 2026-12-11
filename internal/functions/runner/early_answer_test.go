package runner

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Functions that answer before they read the request body (an auth check, for example).
func init() {
	fixtures["early"] = `Deno.serve(() => new Response('unauthorized', { status: 401 }))`
	fixtures["earlythrow"] = `Deno.serve(() => {
  setTimeout(() => { throw new Error('after the answer') }, 0)
  Promise.reject(new Error('rejected after the answer'))
  return new Response('unauthorized', { status: 401 })
})`
	// These read the body after the handler returned: the runtime must not take it.
	fixtures["pipebody"] = `Deno.serve((req) => new Response(req.body))`
	fixtures["pullbody"] = `Deno.serve((req) => new Response(new ReadableStream({
  async pull(c) { c.enqueue(new TextEncoder().encode('got ' + (await req.text()).length)); c.close() } })))`
}

// earlyCall sends one request and returns the status, or 0 with the error text.
func earlyCall(client *http.Client, url, slug, method string, body func() io.Reader, size int) (int, string) {
	var rd io.Reader
	if body != nil {
		rd = body()
	}
	req, _ := http.NewRequest(method, url+"/"+testRef+"/"+slug, rd)
	if size >= 0 && rd != nil {
		req.ContentLength = int64(size)
	}
	req.Header.Set("X-Gb-Fn", testRef+"/"+slug)
	req.Header.Set("X-Gb-Version", "v1")
	signReq(req)
	resp, err := client.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// streamBody is a chunked body (no Content-Length) written in a few pieces.
func streamBody() io.Reader {
	pr, pw := io.Pipe()
	go func() {
		chunk := bytes.Repeat([]byte("s"), 16<<10)
		for i := 0; i < 8; i++ {
			if _, err := pw.Write(chunk); err != nil {
				return
			}
		}
		pw.Close()
	}()
	return pr
}

// A function may answer without reading the request body. Later requests to
// the same worker must still get the function's answer, never a 502.
func TestEarlyAnswerWithoutReadingBody(t *testing.T) {
	_, srv := newTestSupervisor(t, func(c *Config) { c.TimeoutMS = 20000 })
	small := strings.Repeat("x", 200)
	large := strings.Repeat("L", 2<<20)
	cases := []struct {
		name, slug, method string
		body               func() io.Reader
		size               int
	}{
		{"small POST", "early", "POST", func() io.Reader { return strings.NewReader(small) }, len(small)},
		{"large POST", "early", "POST", func() io.Reader { return strings.NewReader(large) }, len(large)},
		{"streamed POST", "early", "POST", streamBody, -1},
		{"GET", "early", "GET", nil, 0},
		{"answer then throw", "earlythrow", "POST", func() io.Reader { return strings.NewReader(small) }, len(small)},
	}
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 16}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bad atomic.Int32
			var first atomic.Value
			check := func(status int, body string) {
				if status != 401 {
					if bad.Add(1) == 1 {
						first.Store(body)
					}
				}
			}
			const seq = 300
			for i := 0; i < seq; i++ {
				check(earlyCall(client, srv.URL, tc.slug, tc.method, tc.body, tc.size))
			}
			var wg sync.WaitGroup
			for g := 0; g < 8; g++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := 0; i < 50; i++ {
						check(earlyCall(client, srv.URL, tc.slug, tc.method, tc.body, tc.size))
					}
				}()
			}
			wg.Wait()
			if n := bad.Load(); n > 0 {
				t.Fatalf("%d of %d requests did not get the function's 401; first: %v", n, seq+400, first.Load())
			}
		})
	}
}

// The unread body is dropped only when the function did not touch it: a body
// that goes into the response is still passed on. The test talks to the worker
// socket: the supervisor is not a full duplex proxy, so an answer that starts
// before the whole body was sent can break on that path (with or without this fix).
func TestBodyReadAfterAnswer(t *testing.T) {
	s, srv := newTestSupervisor(t, nil)
	body := strings.Repeat("b", 300<<10)
	for _, slug := range []string{"pipebody", "pullbody"} {
		if status, got := earlyCall(http.DefaultClient, srv.URL, slug, "GET", nil, 0); status != 200 {
			t.Fatalf("%s: start: %d %q", slug, status, got)
		}
		s.mu.Lock()
		sock := s.workers[testRef+"/"+slug].sock
		s.mu.Unlock()
		client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		}}}
		want := body
		if slug == "pullbody" {
			want = "got 307200"
		}
		for i := 0; i < 20; i++ {
			resp, err := client.Post("http://fn/"+slug, "text/plain", strings.NewReader(body))
			if err != nil {
				t.Fatalf("%s: %v", slug, err)
			}
			got, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || string(got) != want {
				t.Fatalf("%s: %d, %d bytes %.40q", slug, resp.StatusCode, len(got), got)
			}
		}
	}
}

// An upload that never ends to a function that does not read it ends at the
// wall clock limit, and the worker keeps serving.
func TestEndlessBodyEndsAtWallClock(t *testing.T) {
	_, srv := newTestSupervisor(t, func(c *Config) { c.TimeoutMS = 1500 })
	client := &http.Client{}
	endless := func() io.Reader {
		pr, pw := io.Pipe()
		go func() {
			chunk := bytes.Repeat([]byte("e"), 4<<10)
			for {
				if _, err := pw.Write(chunk); err != nil {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		return pr
	}
	t0 := time.Now()
	status, body := earlyCall(client, srv.URL, "early", "POST", endless, -1)
	if status != 546 || time.Since(t0) > 6*time.Second {
		t.Fatalf("endless body: %d %q after %s", status, body, time.Since(t0))
	}
	if status, body := earlyCall(client, srv.URL, "early", "POST", func() io.Reader { return strings.NewReader("x") }, 1); status != 401 {
		t.Fatalf("after the endless body: %d %q", status, body)
	}
}
