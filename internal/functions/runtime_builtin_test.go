package functions

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/project"
)

func testManager() *project.Manager {
	return &project.Manager{
		Cfg: &config.Config{Instance: "tst", PortStart: 57000, PortEnd: 57999, DataDir: "/data"},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestBuiltinMode(t *testing.T) {
	m := testManager()
	for v, want := range map[string]bool{"": false, "container": false, "builtin": true, " Builtin ": true, "BUILTIN": true, "nonsense": false} {
		t.Setenv("KILERSTACK_FUNCTIONS", v)
		if got := builtinMode(m); got != want {
			t.Errorf("KILERSTACK_FUNCTIONS=%q: builtin = %v, want %v", v, got, want)
		}
	}
}

func TestBuiltinSpec(t *testing.T) {
	m := testManager()
	t.Setenv("KILERSTACK_FUNCTIONS_IMAGE", "")
	s := &Service{m: m, dir: "/data/functions", limits: loadLimits(), builtin: true}
	sp := s.spec(57005) // spec dispatches on the mode
	if sp.Image != config.ImageFunctions || sp.Name != "ks-tst-functions" || sp.Network != "ks-tst-net" {
		t.Fatalf("image/name/network: %+v", sp)
	}
	if len(sp.Ports) != 1 || sp.Ports[0] != "127.0.0.1:57005:9000" {
		t.Fatalf("ports: %v", sp.Ports)
	}
	if sp.Labels["kilerstack.role"] != "functions" || sp.Labels["kilerstack.port"] != "57005" || sp.Labels["kilerstack.mode"] != "builtin" {
		t.Fatalf("labels: %v", sp.Labels)
	}
	vols := strings.Join(sp.Volumes, " ")
	if !strings.Contains(vols, "/data/functions:/home/deno/functions:ro") || !strings.Contains(vols, "ks-tst-fndeno:/deno-dir") {
		t.Fatalf("volumes: %v", sp.Volumes)
	}
	extra := strings.Join(sp.Extra, " ")
	for _, want := range []string{"--read-only", "--cap-drop ALL", "--security-opt no-new-privileges", "--pids-limit", "--memory 1g", "host.docker.internal:host-gateway"} {
		if !strings.Contains(extra, want) {
			t.Errorf("missing %q in %v", want, sp.Extra)
		}
	}
	for _, k := range []string{"GB_FUNCTIONS_DIR", "GB_FN_MEMORY_MB", "GB_FN_TIMEOUT_MS", "GB_FN_CPU_SOFT_MS", "GB_FN_CPU_HARD_MS", "GB_FN_MAX_PARALLELISM", "GB_FN_IDLE_SEC"} {
		if sp.Env[k] == "" {
			t.Errorf("env %s is not set", k)
		}
	}
	// no secret or credential goes into the container env or the labels
	for k, v := range sp.Env {
		if strings.Contains(strings.ToLower(k+v), "password") || strings.Contains(strings.ToLower(k), "secret") {
			t.Errorf("env %s=%s looks like a secret", k, v)
		}
	}
	s.builtin = false
	if got := s.spec(57005); got.Image != config.ImageEdgeRuntime {
		t.Fatalf("container mode image: %s", got.Image)
	}
}

func TestFunctionsImageOverride(t *testing.T) {
	t.Setenv("KILERSTACK_FUNCTIONS_IMAGE", "registry.example/fn:1")
	if got := functionsImage(); got != "registry.example/fn:1" {
		t.Fatalf("got %s", got)
	}
}

func TestImageHint(t *testing.T) {
	s := &Service{builtin: true}
	err := s.imageHint(io.ErrUnexpectedEOF)
	if err != io.ErrUnexpectedEOF {
		t.Fatalf("unrelated errors pass through: %v", err)
	}
	if got := s.imageHint(errString("Unable to find image 'x' locally: pull access denied")); !strings.Contains(got.Error(), "build-functions-image.sh") {
		t.Fatalf("hint missing: %v", got)
	}
	s.builtin = false
	e := errString("pull access denied")
	if got := s.imageHint(e); got != error(e) {
		t.Fatalf("container mode adds no hint: %v", got)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
