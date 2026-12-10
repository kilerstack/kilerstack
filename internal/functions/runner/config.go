// Package runner is the supervisor of the builtin Edge Functions runtime.
//
// It runs inside the container image ghcr.io/kilerstack/functions (Deno + the
// kilerstack-fnd binary) and speaks the same HTTP contract as the old
// edge-runtime main worker:
//
//	GET|POST|... /<ref>/<slug>/<rest>?<query>
//	  X-Gb-Fn       "<ref>/<slug>": the function the kilerstack gateway checked verify_jwt for
//	  X-Gb-Version  token of the deploy and the env; a new token replaces the worker
//	  X-Gb-Env      base64 JSON: SUPABASE_* variables and the secrets of the function
//	  X-Gb-Net      optional network list: "-" none, "a.com,b:8080" only these hosts; absent: any host
//	  X-Gb-Sig      HMAC-SHA256 of the headers above (see sign.go)
//
// One plain Deno process (worker.js) runs per function. The supervisor starts it
// on demand, stops it when idle, replaces it on a new version token, restarts it
// after a crash and enforces memory, CPU and wall clock limits.
package runner

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the runtime configuration. LoadConfig fills it from the environment.
type Config struct {
	Listen       string        // GB_FN_LISTEN, default ":9000"
	FunctionsDir string        // GB_FUNCTIONS_DIR: <dir>/<ref>/<slug>/index.ts
	DenoBin      string        // GB_DENO_BIN, default "deno"
	DenoDir      string        // GB_DENO_DIR: module cache shared by all workers
	RunDir       string        // GB_RUN_DIR: unix sockets and the worker script
	MemoryMB     int           // GB_FN_MEMORY_MB: V8 old space of one worker
	TimeoutMS    int           // GB_FN_TIMEOUT_MS: wall clock of one request (and of a start)
	CPUSoftMS    int           // GB_FN_CPU_SOFT_MS: log only; 0 = off
	CPUHardMS    int           // GB_FN_CPU_HARD_MS: kill; 0 = off
	MaxWorkers   int           // GB_FN_MAX_PARALLELISM: processes alive at once
	IdleTimeout  time.Duration // GB_FN_IDLE_SEC: a worker without requests stops after this time
	SigningKey   []byte        // GB_FN_SIGNING_KEY: checks X-Gb-Sig; without it every request is refused
}

// LoadConfig reads the environment and applies defaults and minimums.
func LoadConfig() Config {
	str := func(k, def string) string {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
		return def
	}
	num := func(k string, def int) int {
		if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(k))); err == nil && n >= 0 {
			return n
		}
		return def
	}
	c := Config{
		Listen:       str("GB_FN_LISTEN", ":9000"),
		FunctionsDir: str("GB_FUNCTIONS_DIR", "/home/deno/functions"),
		DenoBin:      str("GB_DENO_BIN", "deno"),
		DenoDir:      str("GB_DENO_DIR", "/deno-dir"),
		RunDir:       str("GB_RUN_DIR", "/run/fnd"),
		MemoryMB:     num("GB_FN_MEMORY_MB", 256),
		TimeoutMS:    num("GB_FN_TIMEOUT_MS", 150_000),
		CPUSoftMS:    num("GB_FN_CPU_SOFT_MS", 0),
		CPUHardMS:    num("GB_FN_CPU_HARD_MS", 0),
		MaxWorkers:   num("GB_FN_MAX_PARALLELISM", 32),
		IdleTimeout:  time.Duration(num("GB_FN_IDLE_SEC", 120)) * time.Second,
		SigningKey:   []byte(strings.TrimSpace(os.Getenv("GB_FN_SIGNING_KEY"))),
	}
	if c.MemoryMB < 16 {
		c.MemoryMB = 16
	}
	if c.TimeoutMS < 1000 {
		c.TimeoutMS = 1000
	}
	if c.MaxWorkers < 1 {
		c.MaxWorkers = 1
	}
	if c.IdleTimeout < time.Second {
		c.IdleTimeout = time.Second
	}
	return c
}

// rssCapBytes is the resident memory at which the supervisor kills a worker.
// V8's old space limit does not cover buffers, wasm or native memory, so this
// is the second line of defence. A Deno process needs ~50 MB before the function runs.
func (c Config) rssCapBytes() uint64 {
	mb := c.MemoryMB + c.MemoryMB/2 + 96
	return uint64(mb) << 20
}
