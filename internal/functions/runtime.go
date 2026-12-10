package functions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/edge"
	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/dockerx"
	"github.com/kilerstack/kilerstack/internal/names"
)

// limits are the resource limits of the runtime. Environment variables
// override the defaults (read when kilerstack starts).
type limits struct {
	MemoryMB       int    // per user worker (KILERSTACK_FN_MEMORY_MB)
	TimeoutMS      int    // wall clock per request (KILERSTACK_FN_TIMEOUT_MS)
	CPUSoftMS      int    // CPU time soft limit, 0 = none (KILERSTACK_FN_CPU_SOFT_MS)
	CPUHardMS      int    // CPU time hard limit, 0 = none (KILERSTACK_FN_CPU_HARD_MS)
	MaxParallelism int    // workers alive at once (KILERSTACK_FN_MAX_PARALLELISM)
	ContainerMem   string // docker --memory of the whole runtime (KILERSTACK_FN_CONTAINER_MEMORY)
	IdleSec        int    // builtin only: stop a function process after this many idle seconds (KILERSTACK_FN_IDLE_SEC)
}

// mainIndexTS is the embedded main worker. A legacy run gets the text of the old
// code base (see names.Set.Rewrite), so the config hash does not change.
func mainIndexTS() []byte { return []byte(names.Current().Rewrite(string(edge.MainIndexTS))) }

func loadLimits() limits {
	num := func(k string, def int) int {
		if n, err := strconv.Atoi(strings.TrimSpace(names.Getenv(k))); err == nil && n >= 0 {
			return n
		}
		return def
	}
	l := limits{
		MemoryMB:       num("KILERSTACK_FN_MEMORY_MB", 256),
		TimeoutMS:      num("KILERSTACK_FN_TIMEOUT_MS", 150_000),
		CPUSoftMS:      num("KILERSTACK_FN_CPU_SOFT_MS", 0),
		CPUHardMS:      num("KILERSTACK_FN_CPU_HARD_MS", 0),
		MaxParallelism: num("KILERSTACK_FN_MAX_PARALLELISM", 32),
		ContainerMem:   strings.TrimSpace(names.Getenv("KILERSTACK_FN_CONTAINER_MEMORY")),
		IdleSec:        num("KILERSTACK_FN_IDLE_SEC", 120),
	}
	if l.MemoryMB < 16 {
		l.MemoryMB = 16
	}
	if l.TimeoutMS < 1000 {
		l.TimeoutMS = 1000
	}
	if l.ContainerMem == "" {
		l.ContainerMem = "1g"
	}
	return l
}

func (s *Service) containerName() string { return s.m.Cfg.Name("functions") }

// pickPort chooses a free loopback port in the gap between the Postgres port
// and the first project port (PortStart+2 .. PortStart+9). PortStart+4 belongs to Realtime, so
// PortStart+5 comes first.
func (s *Service) pickPort() (int, error) {
	c := s.m.Cfg
	for _, off := range []int{5, 6, 7, 8, 9, 3, 2} {
		p := c.PortStart + off
		if l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p))); err == nil {
			l.Close()
			return p, nil
		}
	}
	return 0, fmt.Errorf("no free port for the functions runtime in %d-%d", c.PortStart+2, c.PortStart+9)
}

func (s *Service) spec(port int) dockerx.Spec {
	if s.builtin {
		return s.builtinSpec(port)
	}
	cfg := s.m.Cfg
	l := s.limits
	env := map[string]string{
		"GB_FUNCTIONS_DIR":  "/home/deno/functions",
		"GB_FN_MEMORY_MB":   strconv.Itoa(l.MemoryMB),
		"GB_FN_TIMEOUT_MS":  strconv.Itoa(l.TimeoutMS),
		"GB_FN_CPU_SOFT_MS": strconv.Itoa(l.CPUSoftMS),
		"GB_FN_CPU_HARD_MS": strconv.Itoa(l.CPUHardMS),
		// Checks X-Gb-Sig (runner/sign.go). Workers do not inherit it.
		"GB_FN_SIGNING_KEY": string(s.sigKey),
	}
	ports := []string{fmt.Sprintf("127.0.0.1:%d:9000", port)}
	vols := []string{
		s.dir + ":/home/deno/functions:ro",
		filepath.Join(s.dir, ".main") + ":/home/deno/main:ro",
		cfg.Name("fncache") + ":/root/.cache/deno", // downloaded modules survive a container rebuild
	}
	args := []string{"start", "--main-service", "/home/deno/main", "-p", "9000", "--policy", "per_worker"}
	if l.MaxParallelism > 0 {
		args = append(args, "--max-parallelism", strconv.Itoa(l.MaxParallelism))
	}
	extra := []string{
		// Lets a function reach the host when KILERSTACK_INTERNAL_URL names host.docker.internal.
		"--add-host", "host.docker.internal:host-gateway",
		"--memory", l.ContainerMem,
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	h.Write([]byte(config.ImageEdgeRuntime))
	for _, parts := range [][]string{ports, vols, args, extra} {
		h.Write([]byte("\x00" + strings.Join(parts, "\x01")))
	}
	for _, k := range keys {
		h.Write([]byte("\x00" + k + "=" + env[k]))
	}
	h.Write(mainIndexTS()) // a new main worker recreates the container
	return dockerx.Spec{
		Name:    s.containerName(),
		Image:   config.ImageEdgeRuntime,
		Network: cfg.Network(),
		Env:     env,
		Ports:   ports,
		Volumes: vols,
		Args:    args,
		Extra:   extra,
		Labels: map[string]string{
			names.Current().Label("instance"): cfg.Instance,
			names.Current().Label("role"):     "functions",
			names.Current().Label("port"):     strconv.Itoa(port),
			names.Current().Label("cfg"):      hex.EncodeToString(h.Sum(nil)[:8]),
		},
	}
}

// EnsureRuntime makes the shared edge-runtime container exist, run the
// current config and answer on its health path. It is cheap after the first
// success: callers may call it before every request.
func (s *Service) EnsureRuntime(ctx context.Context) error {
	if s.ready.Load() {
		return nil
	}
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	if s.ready.Load() {
		return nil
	}
	ctx = context.WithoutCancel(ctx)

	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	if !s.builtin { // the builtin runtime has no main worker file
		mainDir := filepath.Join(s.dir, ".main")
		if err := os.MkdirAll(mainDir, 0o755); err != nil {
			return err
		}
		mainFile := filepath.Join(mainDir, "index.ts")
		if cur, err := os.ReadFile(mainFile); err != nil || string(cur) != string(mainIndexTS()) {
			if err := writeFileAtomic(mainFile, mainIndexTS(), 0o644); err != nil {
				return err
			}
		}
	}

	d := s.m.Docker
	name := s.containerName()
	info, err := d.Inspect(ctx, name)
	if err != nil {
		return err
	}
	port := 0
	if info != nil {
		port, _ = strconv.Atoi(info.Labels[names.Current().Label("port")])
	}
	if port == 0 {
		if port, err = s.pickPort(); err != nil {
			return err
		}
	}
	spec := s.spec(port)
	cfgLabel := names.Current().Label("cfg")
	if s.builtin {
		spec.Labels[cfgLabel] = s.builtinCfgHash(ctx, spec)
	}
	if info != nil && info.Labels[cfgLabel] != spec.Labels[cfgLabel] {
		s.m.Log.Info("functions runtime config changed; recreating", "name", name)
		if err := d.Remove(ctx, name); err != nil {
			return err
		}
		info = nil
	}
	switch {
	case info == nil:
		if err := d.EnsureNetwork(ctx, s.m.Cfg.Network()); err != nil {
			return err
		}
		s.m.Log.Info("starting functions runtime", "name", name, "port", port)
		if err := d.RunContainer(ctx, spec); err != nil {
			return err
		}
	case !info.Running:
		if err := d.Start(ctx, name); err != nil {
			return err
		}
	}
	if err := s.waitReady(ctx, port, 90*time.Second); err != nil {
		return err
	}
	s.port.Store(int32(port))
	s.ready.Store(true)
	return nil
}

// waitReady polls the main worker's health path.
func (s *Service) waitReady(ctx context.Context, port int, timeout time.Duration) error {
	client := &http.Client{Timeout: 3 * time.Second}
	url := fmt.Sprintf("http://127.0.0.1:%d/_health", port)
	deadline := time.Now().Add(timeout)
	for {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		info, ierr := s.m.Docker.Inspect(ctx, s.containerName())
		if ierr == nil && (info == nil || (!info.Running && info.Status == "exited")) {
			logs, _ := s.m.Docker.Logs(ctx, s.containerName(), 20)
			return fmt.Errorf("functions runtime exited during start:\n%s", logs)
		}
		if time.Now().After(deadline) {
			logs, _ := s.m.Docker.Logs(ctx, s.containerName(), 20)
			return fmt.Errorf("functions runtime not ready after %s:\n%s", timeout, logs)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// markDown tells the next request to check the container again.
func (s *Service) markDown() { s.ready.Store(false) }

// Logs returns the last lines of the shared runtime container. The runtime
// serves every project, so the lines are not filtered by project.
func (s *Service) Logs(ctx context.Context, tail int) (string, error) {
	return s.m.Docker.Logs(ctx, s.containerName(), tail)
}
