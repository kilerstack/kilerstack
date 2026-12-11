package runner

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests run real Deno processes. They skip when `deno` is not on PATH
// (the container image has it; see the README for how to run them there).

const testRef = "abcd1234"

var fixtures = map[string]string{
	"echo": `Deno.serve(async (req) => {
  const u = new URL(req.url)
  return new Response(JSON.stringify({ method: req.method, path: u.pathname, query: u.search, host: u.host,
    body: await req.text(), gb: [...req.headers.keys()].filter((h) => h.startsWith('x-gb-')) }),
    { headers: { 'content-type': 'application/json', 'access-control-allow-origin': 'https://evil.example' } })
})`,
	"env": `Deno.serve(() => Response.json({ foo: Deno.env.get('FOO'), keys: Object.keys(Deno.env.toObject()).sort() }))`,
	"perms": `Deno.serve(async () => {
  const out = {}
  const t = async (name, f) => { try { await f(); out[name] = 'allowed' } catch (e) { out[name] = e.name + ': ' + String(e.message).slice(0, 60) } }
  await t('read_etc', () => Deno.readTextFile('/etc/hostname'))
  await t('write_tmp', () => Deno.writeTextFile('/tmp/fnd-test-write', 'x'))
  await t('run', () => new Deno.Command('/bin/echo', { args: ['hi'] }).output())
  await t('read_own', () => Deno.readTextFile(new URL(import.meta.url).pathname))
  await t('net', async () => { const l = Deno.listen({ port: 0, hostname: '127.0.0.1' }); l.close() })
  return Response.json(out)
})`,
	"hog": `Deno.serve(() => {
  const chunks = []
  for (let i = 0; i < 4000; i++) { const c = new Uint8Array(4 << 20); c.fill(i % 255); chunks.push(c) }
  return new Response('allocated ' + chunks.length)
})`,
	"slow":   `Deno.serve(async () => { await new Promise((r) => setTimeout(r, 60000)); return new Response('late') })`,
	"spin":   `Deno.serve(() => { while (true) {} })`,
	"crash":  `Deno.serve(() => { Deno.exit(1) })`,
	"throws": `Deno.serve(() => { throw new Error('boom') })`,
	"broken": `export const x = ;`,
	"stream": `Deno.serve(() => {
  const body = new ReadableStream({ async start(c) {
    for (let i = 0; i < 3; i++) { c.enqueue(new TextEncoder().encode('chunk' + i + '\n')); await new Promise((r) => setTimeout(r, 150)) }
    c.close() } })
  return new Response(body, { headers: { 'content-type': 'text/event-stream' } })
})`,
	"ws": `Deno.serve((req) => {
  if (req.headers.get('upgrade') !== 'websocket') return new Response('plain ' + new URL(req.url).pathname)
  const { socket, response } = Deno.upgradeWebSocket(req)
  socket.onmessage = (e) => socket.send('echo:' + e.data)
  return response
})`,
	"dflt": `export default { fetch: () => new Response('default export') }`,
	"dynimport": `Deno.serve(async (req) => {
  const target = new URL(req.url).searchParams.get('url') ?? ''
  try { const m = await import(target); return Response.json({ value: m.value }) }
  catch (e) { return Response.json({ error: e.name, message: String(e.message).slice(0, 200) }) }
})`,
	"fetch": `Deno.serve(async (req) => {
  const target = new URL(req.url).searchParams.get('url') ?? ''
  try { const r = await fetch(target); return Response.json({ status: r.status, body: await r.text() }) }
  catch (e) { return Response.json({ error: e.name }) }
})`,
}

func newTestSupervisor(t *testing.T, mutate func(*Config)) (*Supervisor, *httptest.Server) {
	t.Helper()
	deno, err := exec.LookPath("deno")
	if err != nil {
		t.Skip("deno is not installed")
	}
	root, err := os.MkdirTemp("", "fnd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	funcs := filepath.Join(root, "f")
	for slug, src := range fixtures {
		dir := filepath.Join(funcs, testRef, slug)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "index.ts"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{
		Listen: "127.0.0.1:0", FunctionsDir: funcs, DenoBin: deno,
		DenoDir: filepath.Join(root, "d"), RunDir: filepath.Join(root, "r"),
		MemoryMB: 64, TimeoutMS: 4000, MaxWorkers: 8, IdleTimeout: time.Hour,
		SigningKey: testKey,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	if err := os.MkdirAll(cfg.DenoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go s.monitor(ctx)
	srv := httptest.NewServer(s)
	t.Cleanup(func() { srv.Close(); cancel(); s.StopAll() })
	return s, srv
}

var testKey = []byte("test-signing-key")

// signReq adds the gateway signature of the request's internal headers.
func signReq(req *http.Request) {
	req.Header.Set(SigHeader, Sign(testKey, req.Header.Get("X-Gb-Fn"), req.Header.Get("X-Gb-Version"), req.Header.Get("X-Gb-Env"), req.Header.Get(NetHeader)))
}

func call(t *testing.T, srv *httptest.Server, slug, version string, env map[string]string, method, path, body string) (*http.Response, string) {
	t.Helper()
	b, _ := json.Marshal(env)
	req, _ := http.NewRequest(method, srv.URL+"/"+testRef+"/"+slug+path, strings.NewReader(body))
	req.Header.Set("X-Gb-Fn", testRef+"/"+slug)
	req.Header.Set("X-Gb-Version", version)
	req.Header.Set("X-Gb-Env", base64.StdEncoding.EncodeToString(b))
	signReq(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", slug, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, string(out)
}

func TestRequestContract(t *testing.T) {
	_, srv := newTestSupervisor(t, nil)
	resp, body := call(t, srv, "echo", "v1", nil, "PUT", "/a/b%20c?x=1&y=2", "payload")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	var j struct {
		Method, Path, Query, Body string
		GB                        []string `json:"gb"`
	}
	if err := json.Unmarshal([]byte(body), &j); err != nil {
		t.Fatal(err, body)
	}
	if j.Method != "PUT" || j.Path != "/echo/a/b%20c" || j.Query != "?x=1&y=2" || j.Body != "payload" || len(j.GB) != 0 {
		t.Fatalf("%+v", j)
	}
	if h := resp.Header.Get("Access-Control-Allow-Origin"); h != "" {
		t.Fatalf("access-control-* must be removed, got %q", h)
	}
	// the path of another function than the one checked is refused
	req, _ := http.NewRequest("GET", srv.URL+"/"+testRef+"/echo", nil)
	req.Header.Set("X-Gb-Fn", testRef+"/other")
	signReq(req)
	r2, _ := http.DefaultClient.Do(req)
	if r2.StatusCode != 400 {
		t.Fatalf("mismatch: status %d", r2.StatusCode)
	}
	r2.Body.Close()
	// unknown function
	req, _ = http.NewRequest("GET", srv.URL+"/"+testRef+"/nope", nil)
	req.Header.Set("X-Gb-Fn", testRef+"/nope")
	signReq(req)
	r3, _ := http.DefaultClient.Do(req)
	if r3.StatusCode != 404 {
		t.Fatalf("unknown: status %d", r3.StatusCode)
	}
	r3.Body.Close()
	// a request that the gateway did not sign is refused: no signature, a wrong
	// key, or a signature for other headers (another env)
	for name, sig := range map[string]string{
		"none":      "",
		"wrong key": Sign([]byte("other"), testRef+"/echo", "v1", "", ""),
		"other env": Sign(testKey, testRef+"/echo", "v1", "e30=", ""),
	} {
		req, _ = http.NewRequest("GET", srv.URL+"/"+testRef+"/echo", nil)
		req.Header.Set("X-Gb-Fn", testRef+"/echo")
		req.Header.Set("X-Gb-Version", "v1")
		if sig != "" {
			req.Header.Set(SigHeader, sig)
		}
		r4, _ := http.DefaultClient.Do(req)
		if r4.StatusCode != 403 {
			t.Fatalf("%s: status %d", name, r4.StatusCode)
		}
		r4.Body.Close()
	}
}

func TestEnvIsClosedAndNewVersionReplacesWorker(t *testing.T) {
	t.Setenv("SUPERVISOR_ONLY_SECRET", "nope")
	s, srv := newTestSupervisor(t, nil)
	_, body := call(t, srv, "env", "v1", map[string]string{"FOO": "one"}, "GET", "", "")
	if !strings.Contains(body, `"foo":"one"`) || strings.Contains(body, "SUPERVISOR_ONLY_SECRET") {
		t.Fatalf("v1: %s", body)
	}
	_, body = call(t, srv, "env", "v1", map[string]string{"FOO": "one"}, "GET", "", "")
	if s.Workers() != 1 {
		t.Fatalf("same version must reuse the worker, have %d", s.Workers())
	}
	_, body = call(t, srv, "env", "v2", map[string]string{"FOO": "two"}, "GET", "", "")
	if !strings.Contains(body, `"foo":"two"`) {
		t.Fatalf("v2: %s", body)
	}
	time.Sleep(3 * time.Second) // the retired worker stops
	if s.Workers() != 1 {
		t.Fatalf("old worker must be gone, have %d", s.Workers())
	}
}

func TestPermissions(t *testing.T) {
	_, srv := newTestSupervisor(t, nil)
	_, body := call(t, srv, "perms", "v1", nil, "GET", "", "")
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err, body)
	}
	want := map[string]string{"read_etc": "NotCapable", "write_tmp": "NotCapable", "run": "NotCapable", "read_own": "allowed", "net": "allowed"}
	for k, v := range want {
		if !strings.HasPrefix(got[k], v) {
			t.Errorf("%s = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
}

// fetchWithNet calls the fetch fixture with a network list (X-Gb-Net) and
// returns what the function saw.
func fetchWithNet(t *testing.T, srv *httptest.Server, version, netHdr, target string) map[string]any {
	t.Helper()
	req, _ := http.NewRequest("GET", srv.URL+"/"+testRef+"/fetch?url="+target, nil)
	req.Header.Set("X-Gb-Fn", testRef+"/fetch")
	req.Header.Set("X-Gb-Version", version)
	if netHdr != "" {
		req.Header.Set(NetHeader, netHdr)
	}
	signReq(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	b, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	return out
}

func importWithNet(t *testing.T, srv *httptest.Server, netHdr, target string) map[string]any {
	t.Helper()
	req, _ := http.NewRequest("GET", srv.URL+"/"+testRef+"/dynimport?url="+target, nil)
	req.Header.Set("X-Gb-Fn", testRef+"/dynimport")
	req.Header.Set("X-Gb-Version", "v-"+netHdr)
	if netHdr != "" {
		req.Header.Set(NetHeader, netHdr)
	}
	signReq(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	b, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	return out
}

func TestNetworkList(t *testing.T) {
	s, srv := newTestSupervisor(t, nil)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("hi")) }))
	defer target.Close()
	host := strings.TrimPrefix(target.URL, "http://") // 127.0.0.1:<port>
	_, port, _ := net.SplitHostPort(host)
	other := "http://localhost:" + port // same listener, another host name: not on the list

	if got := fetchWithNet(t, srv, "v1", "", target.URL); got["body"] != "hi" {
		t.Fatalf("no list: %v", got)
	}
	if got := fetchWithNet(t, srv, "v1", host, target.URL); got["body"] != "hi" {
		t.Fatalf("listed host: %v", got)
	}
	if s.Workers() != 1 {
		t.Fatalf("a new list must replace the worker, have %d", s.Workers())
	}
	if got := fetchWithNet(t, srv, "v1", host, other); got["error"] != "NotCapable" {
		t.Fatalf("host not on the list: %v", got)
	}
	if got := fetchWithNet(t, srv, "v1", NoNet, target.URL); got["error"] != "NotCapable" {
		t.Fatalf("no network: %v", got)
	}
	// With a list, import() reaches only Deno's default hosts and the list.
	modSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte("export const value = 42"))
	}))
	defer modSrv.Close()
	modHost := strings.TrimPrefix(modSrv.URL, "http://")
	_, modPort, _ := net.SplitHostPort(modHost)
	if got := importWithNet(t, srv, "", modSrv.URL+"/a.js"); got["value"] != float64(42) {
		t.Fatalf("import without a list: %v", got)
	}
	if got := importWithNet(t, srv, modHost, modSrv.URL+"/b.js"); got["value"] != float64(42) {
		t.Fatalf("import from a listed host: %v", got)
	}
	if got := importWithNet(t, srv, NoNet, "http://localhost:"+modPort+"/c.js"); got["value"] != nil || !strings.Contains(fmt.Sprint(got["message"]), "import access") {
		t.Fatalf("import from a host not on the list: %v", got)
	}
	// A widened list without the gateway's signature is refused.
	req, _ := http.NewRequest("GET", srv.URL+"/"+testRef+"/fetch?url="+other, nil)
	req.Header.Set("X-Gb-Fn", testRef+"/fetch")
	req.Header.Set("X-Gb-Version", "v1")
	req.Header.Set(SigHeader, Sign(testKey, testRef+"/fetch", "v1", "", NoNet)) // valid for "no network"
	req.Header.Set(NetHeader, host+",localhost:"+port)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("widened list: status %d", resp.StatusCode)
	}
	// A bad list that is signed is still refused.
	req, _ = http.NewRequest("GET", srv.URL+"/"+testRef+"/fetch", nil)
	req.Header.Set("X-Gb-Fn", testRef+"/fetch")
	req.Header.Set(NetHeader, "*.example.com")
	signReq(req)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("bad list: status %d", resp.StatusCode)
	}
}

func TestMemoryLimitAndRestart(t *testing.T) {
	_, srv := newTestSupervisor(t, nil)
	resp, body := call(t, srv, "hog", "v1", nil, "GET", "", "")
	if resp.StatusCode != 546 || !strings.Contains(body, "WORKER_LIMIT") {
		t.Fatalf("hog: %d %s", resp.StatusCode, body)
	}
	resp, body = call(t, srv, "echo", "v1", nil, "GET", "", "")
	if resp.StatusCode != 200 {
		t.Fatalf("other function after the hog: %d %s", resp.StatusCode, body)
	}
	resp, _ = call(t, srv, "hog", "v1", nil, "GET", "", "") // a fresh process again
	if resp.StatusCode != 546 {
		t.Fatalf("hog again: %d", resp.StatusCode)
	}
}

func TestWallClockAndStuckLoop(t *testing.T) {
	_, srv := newTestSupervisor(t, func(c *Config) { c.TimeoutMS = 1500 })
	t0 := time.Now()
	resp, body := call(t, srv, "slow", "v1", nil, "GET", "", "")
	if resp.StatusCode != 546 || time.Since(t0) > 6*time.Second {
		t.Fatalf("slow: %d %s after %s", resp.StatusCode, body, time.Since(t0))
	}
	t0 = time.Now()
	resp, _ = call(t, srv, "spin", "v1", nil, "GET", "", "")
	if resp.StatusCode != 546 || time.Since(t0) > 8*time.Second {
		t.Fatalf("spin: %d after %s", resp.StatusCode, time.Since(t0))
	}
	time.Sleep(2500 * time.Millisecond) // the watchdog kills the stuck process
	resp, _ = call(t, srv, "spin", "v1", nil, "GET", "", "")
	if resp.StatusCode != 546 {
		t.Fatalf("spin again (fresh process): %d", resp.StatusCode)
	}
}

func TestCPULimit(t *testing.T) {
	_, srv := newTestSupervisor(t, func(c *Config) { c.TimeoutMS = 20000; c.CPUHardMS = 600 })
	t0 := time.Now()
	resp, body := call(t, srv, "spin", "v1", nil, "GET", "", "")
	if resp.StatusCode != 546 || time.Since(t0) > 5*time.Second {
		t.Fatalf("spin: %d %s after %s", resp.StatusCode, body, time.Since(t0))
	}
}

func TestCrashRestartAndBootError(t *testing.T) {
	_, srv := newTestSupervisor(t, nil)
	resp, body := call(t, srv, "crash", "v1", nil, "GET", "", "")
	if resp.StatusCode != 500 {
		t.Fatalf("crash: %d %s", resp.StatusCode, body)
	}
	resp, body = call(t, srv, "crash", "v1", nil, "GET", "", "")
	if resp.StatusCode != 500 { // a new process crashed again: it was restarted
		t.Fatalf("crash again: %d %s", resp.StatusCode, body)
	}
	resp, body = call(t, srv, "throws", "v1", nil, "GET", "", "")
	if resp.StatusCode != 500 || !strings.Contains(body, "boom") {
		t.Fatalf("throws: %d %s", resp.StatusCode, body)
	}
	resp, body = call(t, srv, "broken", "v1", nil, "GET", "", "")
	if resp.StatusCode != 500 || !strings.Contains(body, "BOOT_ERROR") {
		t.Fatalf("broken: %d %s", resp.StatusCode, body)
	}
}

func TestStreamingAndDefaultExport(t *testing.T) {
	_, srv := newTestSupervisor(t, nil)
	req, _ := http.NewRequest("GET", srv.URL+"/"+testRef+"/stream", nil)
	req.Header.Set("X-Gb-Fn", testRef+"/stream")
	signReq(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	t0 := time.Now()
	line, _ := br.ReadString('\n')
	first := time.Since(t0)
	rest, _ := io.ReadAll(br)
	if line != "chunk0\n" || string(rest) != "chunk1\nchunk2\n" {
		t.Fatalf("stream: %q %q", line, rest)
	}
	if first > 120*time.Millisecond && time.Since(t0) < 300*time.Millisecond {
		t.Fatalf("first chunk arrived with the others (%s): no streaming", first)
	}
	resp2, body := call(t, srv, "dflt", "v1", nil, "GET", "", "")
	if resp2.StatusCode != 200 || body != "default export" {
		t.Fatalf("default export: %d %s", resp2.StatusCode, body)
	}
}

func TestWebSocketUpgrade(t *testing.T) {
	_, srv := newTestSupervisor(t, nil)
	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	fmt.Fprintf(conn, "GET /%s/ws HTTP/1.1\r\nHost: x\r\nX-Gb-Fn: %s/ws\r\nX-Gb-Version: v1\r\nX-Gb-Sig: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n"+
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", testRef, testRef, Sign(testKey, testRef+"/ws", "v1", "", ""))
	br := bufio.NewReader(conn)
	status, _ := br.ReadString('\n')
	if !strings.Contains(status, "101") {
		t.Fatalf("handshake: %q", status)
	}
	for { // skip the headers
		l, err := br.ReadString('\n')
		if err != nil || l == "\r\n" {
			break
		}
	}
	// one masked text frame "hi"
	mask := []byte{1, 2, 3, 4}
	payload := []byte("hi")
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	conn.Write(append([]byte{0x81, 0x80 | byte(len(payload))}, append(mask, payload...)...))
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(br, hdr); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, hdr[1]&0x7f)
	if _, err := io.ReadFull(br, body); err != nil || string(body) != "echo:hi" {
		t.Fatalf("frame: %q %v", body, err)
	}
}

func TestIdleStopAndEviction(t *testing.T) {
	s, srv := newTestSupervisor(t, func(c *Config) { c.IdleTimeout = time.Second; c.MaxWorkers = 2 })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.monitor(ctx)
	call(t, srv, "echo", "v1", nil, "GET", "", "")
	call(t, srv, "dflt", "v1", nil, "GET", "", "")
	call(t, srv, "env", "v1", nil, "GET", "", "") // a third function evicts the oldest idle worker
	if n := s.Workers(); n > 2 {
		t.Fatalf("max workers 2, have %d", n)
	}
	deadline := time.Now().Add(8 * time.Second)
	for s.Workers() > 0 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	if n := s.Workers(); n != 0 {
		t.Fatalf("idle workers must stop, have %d", n)
	}
	resp, _ := call(t, srv, "echo", "v1", nil, "GET", "", "") // starts again on demand
	if resp.StatusCode != 200 {
		t.Fatalf("restart on demand: %d", resp.StatusCode)
	}
}
