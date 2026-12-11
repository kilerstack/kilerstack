package runner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// entrypoints are the file names that make a directory a function (same list as the deploy code).
var entrypoints = []string{"index.ts", "index.tsx", "index.js", "index.jsx", "index.mjs"}

// startError is why a worker did not come up. It carries the answer for the client.
type startError struct {
	status int
	code   string
	msg    string
}

func (e *startError) Error() string { return e.msg }

// proc is one Deno process. A worker may use several in a row when the first
// one fails to load a module that a deploy has just written.
type proc struct {
	cmd     *exec.Cmd
	started time.Time
	done    chan struct{} // closed after Wait returns
	exit    atomic.Value  // string: how the process ended
	oom     atomic.Bool   // V8 printed "heap out of memory"
	stopped atomic.Bool   // the supervisor asked it to stop

	tailMu sync.Mutex
	tail   []string // last output lines, for error messages
}

func (p *proc) pid() int {
	if p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *proc) addTail(line string) {
	p.tailMu.Lock()
	defer p.tailMu.Unlock()
	p.tail = append(p.tail, line)
	if len(p.tail) > 30 {
		p.tail = p.tail[len(p.tail)-30:]
	}
}

func (p *proc) snapshotTail() []string {
	p.tailMu.Lock()
	defer p.tailMu.Unlock()
	return append([]string(nil), p.tail...)
}

// worker is the process (and the HTTP path to it) of one function of one project.
type worker struct {
	s     *Supervisor
	key   string // "<ref>/<slug>"
	ref   string
	slug  string
	token string
	net   []string // hosts it may connect to; nil: any host, empty: none
	sock  string
	proxy *httputil.ReverseProxy
	tr    *http.Transport

	ready    chan struct{} // closed when the start finished, with or without error
	startErr *startError   // read only after ready is closed
	p        atomic.Pointer[proc]
	reason   atomic.Value // "memory", "cpu" or "time": why the supervisor killed it

	// Guarded by Supervisor.mu.
	inflight int
	peak     int
	lastUsed time.Time
	retiring bool // replaced by a newer version: stops when its requests end
	gone     bool // removed from the supervisor's tables
	busy     bool // monitor: a busy period is being measured
	cpuBase  uint64
	cpuSoft  bool
}

func (w *worker) limitReason() string {
	r, _ := w.reason.Load().(string)
	return r
}

// kill stops the process at once. reason is "" for a plain stop.
func (w *worker) kill(reason string) {
	if reason != "" {
		w.reason.CompareAndSwap(nil, reason)
	}
	if p := w.p.Load(); p != nil && p.cmd != nil && p.cmd.Process != nil {
		p.stopped.Store(true)
		_ = syscall.Kill(-p.pid(), syscall.SIGKILL) // the process group
		_ = p.cmd.Process.Kill()
	}
}

// stop asks the process to end and kills it after a short grace time.
func (w *worker) stop() {
	p := w.p.Load()
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return
	}
	p.stopped.Store(true)
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
		w.kill("")
	}
	w.tr.CloseIdleConnections()
}

func (w *worker) waitExit(d time.Duration) bool {
	p := w.p.Load()
	if p == nil {
		return false
	}
	select {
	case <-p.done:
		return true
	case <-time.After(d):
		return false
	}
}

// ping asks the worker's event loop to answer; a worker stuck in a loop does not.
func (w *worker) ping() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://fn/__fnd/ping", nil)
	resp, err := w.tr.RoundTrip(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func newWorker(s *Supervisor, ref, slug, token string, netList []string) *worker {
	w := &worker{
		s: s, key: ref + "/" + slug, ref: ref, slug: slug, token: token, net: netList,
		sock:  filepath.Join(s.cfg.RunDir, fmt.Sprintf("w%d.sock", s.seq.Add(1))),
		ready: make(chan struct{}),
	}
	w.tr = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", w.sock)
		},
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 64,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true, // pass bodies through untouched
	}
	w.proxy = &httputil.ReverseProxy{
		Transport:     w.tr,
		FlushInterval: -1, // stream server-sent events and chunked bodies at once
		Rewrite: func(pr *httputil.ProxyRequest) {
			ri := pr.In.Context().Value(reqKey{}).(*reqInfo)
			pr.Out.URL.Scheme, pr.Out.URL.Host = "http", "fn"
			pr.Out.URL.Path, pr.Out.URL.RawPath = ri.path, ri.rawPath
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			pr.Out.Host = pr.In.Host
			// Rewrite drops the forwarding headers; the function reads them, as before.
			for _, h := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if v, ok := pr.In.Header[h]; ok {
					pr.Out.Header[h] = v
				}
			}
			// x-gb-* belongs to kilerstack; the function never sees it (it carries the secrets).
			for k := range pr.Out.Header {
				if strings.HasPrefix(strings.ToLower(k), "x-gb-") {
					delete(pr.Out.Header, k)
				}
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			for k := range resp.Header {
				if strings.HasPrefix(strings.ToLower(k), "access-control-") {
					delete(resp.Header, k) // the gateway owns CORS
				}
			}
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, r *http.Request, err error) {
			s.proxyError(rw, r, w, err)
		},
	}
	return w
}

// start spawns the process and waits until it listens. It always closes w.ready.
func (w *worker) start(env map[string]string, dir, entry string) {
	defer close(w.ready)
	s := w.s
	deadline := time.Now().Add(time.Duration(s.cfg.TimeoutMS) * time.Millisecond)
	var last *startError
	// A deploy replaces the directory. On bind mounts of Docker Desktop the old
	// tree may show for a moment: retry while the module is "not found".
	for attempt := 0; attempt < 10; attempt++ {
		serr, retry := w.spawn(env, dir, entry, deadline)
		if serr == nil {
			return
		}
		last = serr
		if !retry || time.Now().After(deadline) {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	w.startErr = last
	w.kill("")
	s.dropWorker(w, true)
}

func isNotFound(lines []string) bool {
	for _, l := range lines {
		ll := strings.ToLower(l)
		// e.g. "Module not found ...", "Import '...deno.json' failed, not found."
		if strings.Contains(ll, "not found") || strings.Contains(ll, "no such file") ||
			strings.Contains(ll, "notfound") || strings.Contains(ll, "enoent") {
			return true
		}
	}
	return false
}

// spawn starts one process. retry reports a failure that may pass by itself.
func (w *worker) spawn(env map[string]string, dir, entry string, deadline time.Time) (serr *startError, retry bool) {
	s := w.s
	_ = os.Remove(w.sock)
	args := s.denoArgs(w, dir)
	args = append(args, s.workerPath, w.sock, (&url.URL{Scheme: "file", Path: entry}).String())
	cmd := exec.Command(s.cfg.DenoBin, args...)
	cmd.Dir = dir
	cmd.Env = workerEnv(s.cfg, env)
	cmd.SysProcAttr = sysProcAttr()
	stdout, err1 := cmd.StdoutPipe()
	stderr, err2 := cmd.StderrPipe()
	if err1 != nil || err2 != nil {
		return &startError{500, "WORKER_ERROR", "cannot start the function process"}, false
	}
	p := &proc{cmd: cmd, started: time.Now(), done: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		s.logf("start %s: %v", w.key, err)
		return &startError{500, "WORKER_ERROR", "cannot start the function process"}, false
	}
	w.p.Store(p)
	s.logf("start %s pid=%d version=%s env_keys=%d net=%s", w.key, p.pid(), w.token, len(env), netLog(w.net))

	var pipes sync.WaitGroup
	pipes.Add(2)
	go func() { defer pipes.Done(); w.pump(stdout, p) }()
	go func() { defer pipes.Done(); w.pump(stderr, p) }()
	go func() {
		pipes.Wait() // the pipes must be drained before Wait closes them
		err := cmd.Wait()
		how := "exit status 0"
		if err != nil {
			how = err.Error()
		}
		p.exit.Store(how)
		close(p.done)
		s.onExit(w, p)
	}()

	// Wait until the unix socket accepts connections, the process ends or the time is out.
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-p.done:
			lines := p.snapshotTail()
			return &startError{500, "BOOT_ERROR", bootMessage(lines, p)}, isNotFound(lines)
		case <-tick.C:
			if c, err := net.DialTimeout("unix", w.sock, 200*time.Millisecond); err == nil {
				c.Close()
				return nil, false
			}
			if time.Now().After(deadline) {
				w.kill("time")
				return &startError{546, "WORKER_LIMIT", limitMessage}, false
			}
		}
	}
}

const limitMessage = "Function exceeded a resource limit (memory, CPU or time)"

// bootMessage is the first useful line of the output of a process that did not start.
func bootMessage(lines []string, p *proc) string {
	if p.oom.Load() {
		return limitMessage
	}
	for _, l := range lines {
		if rest, ok := strings.CutPrefix(l, "[fnd-boot-error]"); ok {
			if t := strings.TrimSpace(rest); t != "" {
				return t
			}
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return t
		}
	}
	if how, _ := p.exit.Load().(string); how != "" {
		return "the function process ended while loading: " + how
	}
	return "the function process ended while loading"
}

// pump copies the output of a process to the container log, one tagged line each.
func (w *worker) pump(r io.Reader, p *proc) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			if len(line) > 8000 {
				line = line[:8000] + "..."
			}
			low := strings.ToLower(line)
			if strings.Contains(low, "heap out of memory") || strings.Contains(low, "reached heap limit") {
				p.oom.Store(true)
			}
			p.addTail(line)
			w.s.out("[" + w.key + "] " + line)
		}
		if err != nil {
			return
		}
	}
}

// denoArgs builds the command line. The permissions are the sandbox of a function:
//
//	network     any host, or only the hosts of the function's network list (X-Gb-Net);
//	            with a list, https imports only from Deno's default hosts and the list
//	read        its project directory (code, _shared, import map), the module cache and its socket
//	write       its own unix socket path, nothing else
//	env, sys    the process env holds only what the function gets
//	run, ffi    refused (no subprocesses, no native code)
func (s *Supervisor) denoArgs(w *worker, dir string) []string {
	proj := filepath.Join(s.cfg.FunctionsDir, w.ref)
	args := []string{
		"run", "--quiet", "--no-prompt", "--no-lock", "--no-config",
		"--v8-flags=--max-old-space-size=" + strconv.Itoa(s.cfg.MemoryMB),
		"--allow-env", "--allow-sys", importArgs(w.net),
		"--allow-read=" + strings.Join([]string{proj, s.cfg.DenoDir, w.sock, filepath.Join(s.cfg.RunDir, stdShimName)}, ","),
		"--allow-write=" + w.sock,
	}
	if n := netArgs(w.net); n != "" {
		args = append(args, n)
	}
	shim := filepath.Join(s.cfg.RunDir, stdShimName)
	im := importMapFor(s.cfg.FunctionsDir, w.ref, w.slug)
	if urls := stdServeURLs(proj, dir); len(urls) > 0 {
		if merged, err := writeShimImportMap(s.cfg.RunDir, w.ref, w.slug, im, urls, shim); err == nil {
			im = merged
		} else {
			s.logf("%s/%s: std/http stand-in not used: %v", w.ref, w.slug, err)
		}
	}
	if im != "" {
		args = append(args, "--import-map="+im)
	}
	return args
}

// importMapFor returns the import map of a function: its own deno.json or
// import_map.json first, then the one of the project directory.
func importMapFor(root, ref, slug string) string {
	for _, d := range []string{filepath.Join(root, ref, slug), filepath.Join(root, ref)} {
		for _, n := range []string{"deno.json", "deno.jsonc", "import_map.json"} {
			p := filepath.Join(d, n)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
	}
	return ""
}

// workerEnv is the whole environment of a worker: the function's variables and
// a few Deno settings. Nothing of the supervisor's environment passes through.
func workerEnv(cfg Config, user map[string]string) []string {
	out := make([]string, 0, len(user)+6)
	for k, v := range user {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.Contains(v, "\x00") {
			continue
		}
		out = append(out, k+"="+v)
	}
	// Fixed values come last and win.
	return append(out,
		"DENO_DIR="+cfg.DenoDir,
		"HOME="+cfg.RunDir,
		"NO_COLOR=1",
		"DENO_NO_UPDATE_CHECK=1",
		"DENO_NO_PACKAGE_JSON=1",
	)
}

// entryFor finds the entry file of a function directory.
func entryFor(dir string) (string, error) {
	for _, n := range entrypoints {
		p := filepath.Join(dir, n)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", errors.New("no entrypoint")
}
