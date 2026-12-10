package functions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/dockerx"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
)

// builtinMode reads KILERSTACK_FUNCTIONS: "builtin" runs functions on plain
// Deno under the kilerstack supervisor (package runner); "container" (the
// default) keeps the shared edge-runtime container.
func builtinMode(m *project.Manager) bool {
	switch v := strings.ToLower(strings.TrimSpace(names.Getenv("KILERSTACK_FUNCTIONS"))); v {
	case "builtin":
		return true
	case "", "container":
		return false
	default:
		m.Log.Warn("functions: unknown KILERSTACK_FUNCTIONS value; using container", "value", v)
		return false
	}
}

// functionsImage is the image of the builtin runtime. KILERSTACK_FUNCTIONS_IMAGE
// overrides the pinned one (a local build, a mirror).
func functionsImage() string {
	if v := strings.TrimSpace(names.Getenv("KILERSTACK_FUNCTIONS_IMAGE")); v != "" {
		return v
	}
	return config.ImageFunctions
}

// builtinSpec is the container of the builtin runtime: the same name, port and
// health path as the edge-runtime container, so the gateway code, the panel
// logs and the instance cleanup do not know the difference. The supervisor
// (cmd/kilerstack-fnd) is the entrypoint and starts one Deno process per function.
func (s *Service) builtinSpec(port int) dockerx.Spec {
	cfg := s.m.Cfg
	l := s.limits
	env := map[string]string{
		"GB_FUNCTIONS_DIR":      "/home/deno/functions",
		"GB_FN_LISTEN":          ":9000",
		"GB_FN_MEMORY_MB":       strconv.Itoa(l.MemoryMB),
		"GB_FN_TIMEOUT_MS":      strconv.Itoa(l.TimeoutMS),
		"GB_FN_CPU_SOFT_MS":     strconv.Itoa(l.CPUSoftMS),
		"GB_FN_CPU_HARD_MS":     strconv.Itoa(l.CPUHardMS),
		"GB_FN_MAX_PARALLELISM": strconv.Itoa(l.MaxParallelism),
		"GB_FN_IDLE_SEC":        strconv.Itoa(l.IdleSec),
		// Checks X-Gb-Sig (runner/sign.go). Workers do not inherit it.
		"GB_FN_SIGNING_KEY": string(s.sigKey),
	}
	extra := []string{
		// Lets a function reach the host when KILERSTACK_INTERNAL_URL names host.docker.internal.
		"--add-host", "host.docker.internal:host-gateway",
		"--memory", l.ContainerMem,
		// The container is the outer wall around the Deno permissions.
		"--read-only",
		"--tmpfs", "/run/fnd:rw,noexec,nosuid,nodev,size=16m,uid=1993,gid=1993,mode=0700",
		"--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=64m,uid=1993,gid=1993,mode=1777",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--pids-limit", "1024",
	}
	return dockerx.Spec{
		Name:    s.containerName(),
		Image:   functionsImage(),
		Network: cfg.Network(),
		Env:     env,
		Ports:   []string{fmt.Sprintf("127.0.0.1:%d:9000", port)},
		Volumes: []string{
			s.dir + ":/home/deno/functions:ro",
			cfg.Name("fndeno") + ":/deno-dir", // downloaded modules survive a container rebuild
		},
		Extra: extra,
		Labels: map[string]string{
			names.Current().Label("instance"): cfg.Instance,
			names.Current().Label("role"):     "functions",
			names.Current().Label("mode"):     "builtin",
			names.Current().Label("port"):     strconv.Itoa(port),
		},
	}
}

// builtinCfgHash changes when the container must be recreated: image (by id, so
// a rebuilt local image counts), ports, volumes, flags and limits.
func (s *Service) builtinCfgHash(ctx context.Context, spec dockerx.Spec) string {
	h := sha256.New()
	h.Write([]byte("builtin\x00" + spec.Image))
	if id, err := s.m.Docker.Run(ctx, "image", "inspect", "--format", "{{.Id}}", spec.Image); err == nil {
		h.Write([]byte("\x00" + strings.TrimSpace(id)))
	}
	for _, parts := range [][]string{spec.Ports, spec.Volumes, spec.Extra} {
		h.Write([]byte("\x00" + strings.Join(parts, "\x01")))
	}
	keys := make([]string, 0, len(spec.Env))
	for k := range spec.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		h.Write([]byte("\x00" + k + "=" + spec.Env[k]))
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// imageHint adds the way out when docker cannot find the builtin image.
func (s *Service) imageHint(err error) error {
	if !s.builtin || err == nil {
		return err
	}
	m := strings.ToLower(err.Error())
	if strings.Contains(m, "pull access denied") || strings.Contains(m, "not found") ||
		strings.Contains(m, "manifest unknown") || strings.Contains(m, "unable to find image") {
		return fmt.Errorf("%w\nthe functions image %s is not available: build it with scripts/build-functions-image.sh "+
			"or set KILERSTACK_FUNCTIONS_IMAGE (or use KILERSTACK_FUNCTIONS=container)", err, functionsImage())
	}
	return err
}
