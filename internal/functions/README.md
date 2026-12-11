# functions

Supabase Edge Functions for kilerstack. Two runtimes, one contract (`/functions/v1/<slug>`, `verify_jwt`, secrets, `SUPABASE_*` env, admin API, panel):

| `KILERSTACK_FUNCTIONS` | Runtime |
|---|---|
| `container` (default) | One shared `supabase/edge-runtime` container; one V8 isolate per function. Described first below. |
| `builtin` | Plain Deno (MIT) under the kilerstack supervisor, one process per function. See [Builtin runtime](#builtin-runtime-kilerstack_functionsbuiltin). |

With the switch off, nothing changes. The gateway code, the admin API, the panel and the metrics are the same in both modes.

```
supabase-js ── /functions/v1/<slug> ──> gateway
                                          │  (apikey check skipped; verify_jwt is checked here, in handler.ServeProject)
                                          ▼
                       127.0.0.1:<port> ── /<ref>/<slug>/<rest> ──> shared edge-runtime container
                                                                      main worker (edge/main/index.ts)
                                                                        └─ user worker per ref/slug
```

## Pieces

| File | What |
|---|---|
| `edge/main/index.ts` | Main worker. Parses `/<ref>/<slug>`, reads the env from the `X-Gb-Env` header, picks an import map, opens the user worker with memory and time limits, answers 546 when a limit stops it. |
| `edge/embed.go` | Embeds the main worker. kilerstack writes it to `$DATA/functions/.main/index.ts` and mounts it. |
| `gateway.go` | `/functions/v1` handler: function lookup, `verify_jwt`, env header, runtime start, reverse proxy (streams, strips `Access-Control-*`). |
| `runtime.go` | The one container `ks-<instance>-functions`: create, recreate on config drift, health wait, limits. |
| `admin.go` | Admin API (below). |
| `archive.go` | Safe tar.gz extraction, function discovery, `PackDir` (for the CLI). |
| `functions.go` | State, meta table access, per-function env, network list header, project hooks. |
| `snapshot.go` | Function rows and settings for project backups (`internal/backup`). |
| `owned.go` | Functions that belong to a plugin: deploy, disable, remove; the owner env hook. |
| `runner/netlist.go` | Host checks and the `X-Gb-Net` format of the network list. |

## Files on disk

```
$KILERSTACK_DATA_DIR/functions/
  .main/index.ts          main worker (mounted read-only at /home/deno/main)
  .staging/               temporary upload trees
  <ref>/
    <slug>/index.ts       one directory per function (supabase/functions layout)
    _shared/              shared code, imported as ../_shared/x.ts
    deno.json | import_map.json   import map (a function's own file wins over the root one)
```

The whole directory is mounted read-only at `/home/deno/functions`. Project backups include it (`docs/ops.md`).
Secrets are not on disk (only in the meta DB): kilerstack sends the env of the function (`SUPABASE_*` and the secrets it
may see) with every request in the internal header `X-Gb-Env` (base64 JSON, max 32 KB of secrets in total). The main
worker removes it before the function runs.
(The first design said `.env.json`. A file on a bind mount was unreliable on Docker Desktop: the worker sometimes read an
empty file right after a rewrite.)

## Admin API

All routes need the admin session or token (`Authorization: Bearer gbt_...`).

| Route | What |
|---|---|
| `GET /api/admin/projects/{ref}/functions` | List: slug, verify_jwt, version, deployed_at, url, isolated, net_allow. |
| `POST /api/admin/projects/{ref}/functions` | Deploy. Body: tar.gz of a `supabase/functions` tree (max 64 MB). Query: `only=a,b`, `no_verify_jwt=a,b`, `prune=true`. |
| `PATCH /api/admin/projects/{ref}/functions/{slug}` | `{"verify_jwt": false, "isolated": true, "net_allow": ["api.example.com"]}`. Every field is optional. See [Isolated functions](#isolated-functions-and-network-lists). |
| `DELETE /api/admin/projects/{ref}/functions/{slug}` | Remove files and row. |
| `GET /api/admin/projects/{ref}/functions/secrets` | Secret names (never values); `scoped`: name to the functions it names. |
| `PUT /api/admin/projects/{ref}/functions/secrets` | `{"set": {"NAME": "value"}, "delete": ["NAME"], "functions": ["a"]}`. `SUPABASE_*` is reserved. `functions` applies to the names in `set`: a list limits them to those functions, `null` makes them project-wide. Without it a new secret is project-wide and an existing one keeps its list. |
| `GET /api/admin/projects/{ref}/functions/logs?tail=200` | Last lines of the shared runtime (all projects mixed). |

Deploy rules:

- A function is a top-level directory with `index.ts` (or `.tsx .js .jsx .mjs`). Other top-level entries (`_shared`, `deno.json`, ...) are shared files and replace the old ones.
- Every deployed function gets `verify_jwt=true` unless it is in `no_verify_jwt` (like `config.toml` in the Supabase CLI). Use `PATCH` to flip one function without a deploy.
- `only` deploys a subset. `prune=true` removes functions that are not in the archive.
- The archive may be packed at the project root: `functions/` or `supabase/functions/` is found automatically.
- Refused: absolute paths, `..`, links, device files, more than 20000 entries, more than 256 MB extracted. Dotfiles (`.env`, `.git`) are skipped.
- A deploy changes the worker token, so the next request opens a fresh user worker. A secret or settings change does the same.
- A new function gets the default settings (`isolated=false`, `net_allow=null`). A redeploy keeps its settings.
- A request in the few milliseconds of a directory swap can fail once. The main worker also retries (up to ~1.5 s) when the entrypoint is "not found" right after a deploy: Docker Desktop bind mounts can show the old tree for a moment.

```sh
tar -czf - -C supabase/functions . |
  curl -X POST "$KILERSTACK_URL/api/admin/projects/$REF/functions?no_verify_jwt=webhook" \
       -H "Authorization: Bearer $KILERSTACK_TOKEN" --data-binary @-
```

CLI code can call `functions.PackDir(dir, w)` to build the same archive.

## verify_jwt

The handler checks `Authorization: Bearer <jwt>` (the `apikey` acts as the bearer when the header is missing): HS256 signature with the project secret, expiry, a `role` claim. Any role passes (anon, authenticated, service_role). Missing: 401 `Missing authorization header`. Bad: 401 `Invalid JWT`. With `verify_jwt=false` no key is needed.

## Environment of a function

A normal function gets `SUPABASE_URL`, `SUPABASE_ANON_KEY`, `SUPABASE_SERVICE_ROLE_KEY`, `SUPABASE_DB_URL`, the
project-wide secrets and the secrets that name it. An isolated function gets less: see
[Isolated functions](#isolated-functions-and-network-lists).

`SUPABASE_URL` is `<KILERSTACK_INTERNAL_URL or host.docker.internal / bridge gateway IP>/p/<ref>`: path mode through the gateway, so it works in host mode too and needs no DNS. The container also gets `--add-host host.docker.internal:host-gateway`. `SUPABASE_DB_URL` uses the project's own login `<db>_fn` (for example `p_abcd_fn`), never the cluster-wide `postgres` role (`dbrole.go`):

- CONNECT on the project database only. Other project databases and the meta DB answer `permission denied`.
- `BYPASSRLS`, the table rights of `service_role`, and all rights on the `auth` schema (through the group `functions_db`, migration `0360`).
- No DDL and no `set role postgres`. Run schema changes as migrations (`kilerstack db push`). This differs from Supabase, which hands functions `postgres`.
- The password is an HMAC of the cluster DB password: nothing is stored, and a function cannot work back to the cluster password.
- kilerstack creates the login on the first function request of a project and checks it again every 5 minutes. Project delete drops it.

## Isolated functions and network lists

Two settings per function (table `function_settings`, meta migration `0370`). They are the base of plugins
(`docs/plugins.md`, Phase 0). A function without them behaves as before.

**Isolated** (`isolated: true`). The env holds only:

- `SUPABASE_URL` and `SUPABASE_ANON_KEY`;
- the secrets whose function list names this function.

No `SUPABASE_SERVICE_ROLE_KEY`, no `SUPABASE_DB_URL`, no project-wide secret. Works in both runtimes.

**Secret lists.** A secret can name the functions that see it (`project_env.functions`):

| Secret | Normal function | Isolated function |
|---|---|---|
| no list (project-wide, the default) | sees it | never |
| list that names the function | sees it | sees it |
| list that does not name it | never | never |

So a secret for one function never leaks to the others. A function whose secret is missing still starts; the variable is
just absent. CLI:

```sh
kilerstack functions config <ref> <slug> --isolated [--net api.example.com,10.0.0.5:8080]
kilerstack functions config <ref> <slug> --isolated=false --net any
kilerstack functions secrets set <ref> STRIPE_KEY=sk_... --functions pay      # --functions all: project-wide
kilerstack functions secrets list|unset <ref> ...
```

**Network list** (`net_allow`, builtin runtime only). `null`: any host (the default). A list of `host` or `host:port`
entries (names or IP addresses, `[v6]:port`; no wildcards): the worker starts with Deno `--allow-net=<hosts>`. `[]`: no
network. A call to another host fails with `NotCapable` (Deno 2's name for a missing permission). With a list,
`https:` imports work only from Deno's default import hosts (`deno.land`, `jsr.io`, `esm.sh`, `cdn.jsdelivr.net`,
`raw.githubusercontent.com`, `gist.githubusercontent.com`) and the listed hosts, so `import()` cannot reach other hosts.
`npm:` packages still come from the npm registry.

- In builtin mode an isolated function always has a list. Isolating a function without one sets `[]`, and `null` is
  refused. kilerstack adds the host of `SUPABASE_URL` to the list of an isolated function, so supabase-js works in it.
  A normal function with a list gets no implicit host.
- The gateway sends the list in `X-Gb-Net` (`-` for none, comma separated hosts). The signature `X-Gb-Sig` covers it,
  so a function that calls the runtime port directly cannot widen its list. The supervisor checks the hosts again.
  A change replaces the running worker (the list is part of the version token).
- Container mode (edge-runtime) cannot limit one function: the API refuses a non-null `net_allow`. A function that still
  has one (after a switch from builtin) answers 503 instead of running without the limit.

The panel shows an "isolated" badge and the network list (read only).

## Plugin functions (owned functions)

A plugin (`internal/plugin`, [docs/plugins.md](../../docs/plugins.md)) deploys its functions as `<id>-<slug>` through
`DeployOwned`. `function_settings.owner` holds the plugin id (meta migration `0380`), `disabled` makes the function answer 503.

- An owned function is always isolated. Its env: `SUPABASE_URL`, `SUPABASE_ANON_KEY`, the `PLUGIN_<ID>_*` secrets
  whose list names it, and what the owner hook adds (`SetOwnerEnv`): `SUPABASE_DB_URL` of the plugin login and the
  settings as `PLUGIN_<ID>_SETTING_<KEY>`. Never the service key.
- Its network list is the `net:` hosts of the manifest, the host of `SUPABASE_URL` and the database host.
- The functions API refuses to `PATCH`, `DELETE` or redeploy an owned function; `prune` keeps it.
- Secrets named `PLUGIN_*` belong to plugins: `PUT .../functions/secrets` refuses them, and normal functions never see
  them, whatever their list says.
- Backups keep `owner` and `disabled` in the snapshot.

## Limits (env of the kilerstack process)

| Variable | Default | Meaning |
|---|---|---|
| `KILERSTACK_FN_MEMORY_MB` | 256 | Memory of one user worker. |
| `KILERSTACK_FN_TIMEOUT_MS` | 150000 | Wall clock of one request. |
| `KILERSTACK_FN_CPU_SOFT_MS`, `KILERSTACK_FN_CPU_HARD_MS` | 0 (off) | CPU time limits. |
| `KILERSTACK_FN_MAX_PARALLELISM` | 32 | Workers alive at once. |
| `KILERSTACK_FN_CONTAINER_MEMORY` | `1g` | Docker `--memory` of the whole runtime. |

A changed limit recreates the runtime container the next time it is ensured.
A function that hits a limit gets 546 `WORKER_LIMIT`; the runtime and other functions keep running.

## Ports and lifecycle

- The container publishes `127.0.0.1:<port>`: the first free port of `PortStart+4 .. +9`, then `+3`, `+2`. The port is stored in the container label `kilerstack.port`.
- It starts lazily: at the first deploy, at the first call, or at kilerstack start when a project has functions. Idle projects cost no RAM.
- Module downloads (esm.sh, jsr, npm) are cached in the volume `ks-<instance>-fncache`.
- Project delete removes `functions/<ref>/`; the meta rows go with the project row.

## Known limits

- One runtime serves all projects: a crash or a memory hog affects every project until Docker restarts it. Worker limits reduce the risk.
- User workers cannot read host files (tested: `Deno.readTextFile` answers NotFound), so they cannot read another project's code. `SUPABASE_DB_URL` opens only the project's own database (see above).
- A function can reach the runtime port (`127.0.0.1:9000`) from inside the container. The runtime therefore accepts only requests whose `X-Gb-Fn`, `X-Gb-Version`, `X-Gb-Env` and `X-Gb-Net` carry the gateway's signature (`X-Gb-Sig`, HMAC-SHA256 with `GB_FN_SIGNING_KEY`; `runner/sign.go`). A forged call to another project's function, or a widened network list, answers 403.
- kilerstack is still meant for your own projects, not for untrusted tenants: network access is not filtered unless a function has a network list (builtin only), and the Deno sandbox is weaker than a VM.
- The first request after a container (re)start can fail once with a DNS error while Docker DNS settles; a retry works.

### Routes for the panel screens (`admin_panel_*.go`)

| Route | What |
|---|---|
| `GET /functions/{slug}/metrics?range=15m\|1h\|3h\|1d` | Invocations, 4xx and 5xx counts, average and maximum run time, bars per time slot. In memory (`metrics_counter.go`): 24 hours, minute slots, reset when kilerstack restarts. |
| `GET /functions/{slug}/invocations` | The newest 100 requests (time, method, path without query, status, duration). |
| `GET /functions/{slug}/files`, `/file?path=`, `/download?format=tar.gz\|zip` | Read-only source: the function directory plus shared entries (`_shared/`, `deno.json`). No dotfiles, no links, no other function. |
| `POST /functions/{slug}/invoke` | Test panel: one request from the panel server to the gateway of this project. Body `{method, path, query, headers, body, auth: anon\|service\|user\|none, user_id}`. Keys stay on the server. Path and headers are checked (no dot segments, no hop-by-hop headers, max 1 MB body, 512 KB answer). |
| `GET /functions/secrets/meta` | Secret names, SHA-256 digest (first 12 hex digits) and last update. Values are never returned. |

The deploy route also takes a `.zip` (same checks as the tar.gz: no links, no `..`, same size limits).

## Builtin runtime (`KILERSTACK_FUNCTIONS=builtin`)

```
supabase-js ── /functions/v1/<slug> ──> gateway (verify_jwt in handler.ServeProject)
                                          │
                       127.0.0.1:<port> ── /<ref>/<slug>/<rest> ──> container ks-<instance>-functions
                                                                      kilerstack-fnd (Go supervisor, internal/functions/runner)
                                                                        └─ deno run worker.js   one process per ref/slug
                                                                              └─ your index.ts  (Deno.serve is captured by worker.js)
```

### Where Deno runs, and why

Deno runs in a container (`ghcr.io/kilerstack/functions`: Deno + `kilerstack-fnd`), not on the host. Reasons:

1. A server needs only Docker. kilerstack already needs it for Postgres. Nobody has to install or update Deno on the host.
2. The Deno version is pinned in `images/functions/Dockerfile`, like every other image. The e2e suite runs against the version a server runs.
3. The container is an outer wall (read-only root, no capabilities, no new privileges, memory limit, pids limit) around the Deno permissions.
4. The supervisor reads `/proc` for CPU time and memory. That works the same on Linux servers and on macOS development machines (Docker Desktop, OrbStack).
5. Same name, port, health path and log stream as the edge-runtime container: gateway, panel logs, `instance-clean.sh` and the Docker restart policy need no change.

The cost: one more image (211 MB, against 685 MB for edge-runtime) and a pull on first use. Build it from a checkout with
`scripts/build-functions-image.sh`, or set `KILERSTACK_FUNCTIONS_IMAGE`. GitHub Actions (`.github/workflows/functions-image.yml`)
builds `linux/amd64` and `linux/arm64`.

### The supervisor (`internal/functions/runner`, binary `cmd/kilerstack-fnd`)

| Duty | How |
|---|---|
| Start on demand | The first request for `<ref>/<slug>` starts `deno run worker.js`. Requests that arrive during the start wait for it. The wait counts against the wall clock limit. |
| Stop when idle | A process without requests stops after `KILERSTACK_FN_IDLE_SEC` (120). The next request starts it again. |
| Replace on deploy, secret or settings change | The version token (deploy + env hash + network list) changes. The old process finishes its running requests and stops. The new one takes the next request. |
| Restart after a crash | A process that exits leaves the table. The next request starts a new one. Five fast exits (under 3 s) within 10 s trigger a 3 s cool-down with `503` and `Retry-After`. |
| Limits | See below. |
| Parallelism | `KILERSTACK_FN_MAX_PARALLELISM` (32) processes at once. At the cap the idle process that was used longest ago stops. If none is idle: `503`. |
| Logs | Output of a process goes to the container log, one tagged line each: `[<ref>/<slug>] <line>`. Supervisor events are `[fnd] start|stop|idle|limit|crash ...`. Secrets are never logged. |

`worker.js` replaces `Deno.serve` before it imports the function, so code written for Supabase Edge Functions runs unchanged
(`Deno.serve(handler)`, `Deno.serve(options, handler)`, `export default { fetch }`). `EdgeRuntime.waitUntil(promise)` is a shim: the
process keeps running after the response, so the promise runs on (until the idle stop). The Supabase-only APIs `Supabase.ai` and the
`EdgeRuntime.userWorkers` API are not available.

A function may answer before it reads the request body (for example `return new Response('unauthorized', { status: 401 })`
before an auth check parses the body). Deno closes the connection after such an answer, and the request still sending the body,
or the next one on that connection, failed with `502`. So `worker.js` reads and drops the unread body before the answer goes out.
The answer then leaves after the whole body arrived. The wall clock limit bounds a body that never ends. A body that the function
started to read, or returned as the response body, is not touched. Read the body before you return the response, or as soon as
the response stream starts: a body that is still unread when the handler returns is dropped.

The supervisor is not a full duplex proxy: an answer that starts while the body is still being sent (for example
`new Response(req.body)` with a large body) can break.

### Limits (builtin)

| Variable | Default | What happens |
|---|---|---|
| `KILERSTACK_FN_MEMORY_MB` | 256 | V8 old space (`--v8-flags=--max-old-space-size`). The supervisor also kills a process whose resident memory passes `1.5 x limit + 96 MB` (buffers and wasm are outside the V8 heap). Answer: `546 WORKER_LIMIT`. |
| `KILERSTACK_FN_TIMEOUT_MS` | 150000 | Wall clock of one request (also of a start). The client gets `546`. The supervisor then pings the process. A process stuck in a loop does not answer and is killed. A process that only waits stays alive. |
| `KILERSTACK_FN_CPU_HARD_MS` | 0 (off) | CPU time of a busy period (the time with at least one request), per parallel request. The process is killed. The CPU time of the start (loading modules) does not count. The check runs every 250 ms. |
| `KILERSTACK_FN_CPU_SOFT_MS` | 0 (off) | Same measure; the supervisor only writes a warning to the log. |
| `KILERSTACK_FN_IDLE_SEC` | 120 | Idle time before a process stops. |
| `KILERSTACK_FN_MAX_PARALLELISM` | 32 | Processes alive at once. |
| `KILERSTACK_FN_CONTAINER_MEMORY` | `1g` | Docker `--memory` of the whole runtime. |

A limit stops one function process. Other functions and projects keep running. CPU time is a per-process measure: if one process
serves many requests at once, a CPU hog among them stops all of them.

### Isolation: how it differs from edge-runtime

| | edge-runtime (`container`) | builtin |
|---|---|---|
| Unit of isolation | V8 isolate inside one shared process | One OS process per function (own V8, own heap) |
| A crash, an out-of-memory error or a stuck loop in one function | Can stop the shared runtime and every project until Docker restarts it | Stops that one process. The supervisor and all other functions run on. |
| Memory limit | Per isolate (V8 heap) | Per process: V8 heap limit and a resident memory cap |
| CPU limit | Per request (isolate CPU timer) | Per busy period, measured from `/proc`, checked every 250 ms |
| Network | Allowed. Not filtered (a network list is refused) | Any host, or only the hosts of the function's network list |
| Files | Host files not visible; `/tmp` of the shared container is writable | Read: the project's own directory (code, `_shared`, import map), the module cache, its socket. Write: its own socket only. |
| Subprocesses, FFI | Refused | Refused (`--allow-run`, `--allow-ffi` are not given) |
| Environment | Only what the function gets | Only what the function gets. The process env holds nothing of the supervisor. |
| Other projects | Separate isolates in one process | Separate processes. The module cache is shared (public code). |
| Root filesystem | Writable | Read-only, tmpfs for sockets, no capabilities |

What stays the same in both modes: `SUPABASE_DB_URL` is the project's own login (see "Environment of a function"), and the runtime
refuses requests without the gateway signature (`X-Gb-Sig`). kilerstack is for your own projects, not for untrusted tenants.
Network access is not filtered unless a function has a network list. The Deno sandbox is weaker than a VM: a bug in Deno or V8 could reach the
supervisor process and the files it can read (the functions directory, read-only).

Deno permissions of a worker: `--allow-net` (or `--allow-net=<hosts>`, or none: see the network list), `--allow-env --allow-sys --allow-import`, `--allow-read=<project dir>,<module cache>,<socket>`,
`--allow-write=<socket>`, `--no-prompt`. `--allow-sys` is on because Node-compatible npm packages ask for host information.
`--allow-import` lets `https:` imports from any host, like the old runtime. A function with a network list gets
`--allow-import=<Deno's default hosts>,<its hosts>`.

### Files, ports, lifecycle (builtin)

- The container, its port (first free of `PortStart+5..+9, +3, +2`) and its health path are the same as in `container` mode.
  A mode switch recreates the container (the label `kilerstack.cfg` changes). The container's image id is part of that label,
  so a rebuilt local image recreates it too.
- The functions directory is mounted read-only at `/home/deno/functions`. The module cache is the volume `ks-<instance>-fndeno`
  (`/deno-dir`). It is separate from the edge-runtime cache, because the owner differs (user `deno`, not root).
- No main worker file is written in `builtin` mode.
- Tests: `go test ./internal/functions/runner` runs unit tests and, when `deno` is on the PATH, integration tests with real Deno
  processes (limits, permissions, crash restart, streaming). Without Deno on the host, run the tests inside the image:
  `GOOS=linux GOARCH=arm64 go test -c -o /tmp/runner.test ./internal/functions/runner` and
  `docker run --rm --user deno -v /tmp/runner.test:/runner.test:ro --tmpfs /tmp:exec,uid=1993,gid=1993 --entrypoint /runner.test denoland/deno:debian-2.5.6 -test.v`
  (use `GOARCH=amd64` on an Intel machine).
  The e2e files `functions.test.mjs`, `panel-functions.test.mjs` and `functions-extra.test.mjs` run in both modes.

### Measured (one machine, arm64, OrbStack, warm module cache, 2026-12-09)

| | edge-runtime (`container`) | builtin |
|---|---|---|
| Image size | 685 MB | 211 MB |
| Container idle (up, no function called), `docker stats` | 19 MiB | 2 MiB |
| 3 functions warm (hello, echo, one with supabase-js) | 87-91 MiB | 65-88 MiB |
| 1 function warm after a restart | 33 MiB | 17 MiB |
| First request of a function, runtime already up (hello / echo / supabase-js) | 68 / 47 / 127 ms | 103 / 41 / 116 ms |
| Container removed, first 200 after that (runtime start + one cold function) | 0.91-0.96 s | 0.34-0.62 s |

A process costs more to start than an isolate (about +30 ms for a plain function) and each warm process holds its own V8
(about 15-25 MiB for a small function). The shared edge-runtime container holds a fixed 19 MiB base. Builtin wins when functions are idle
(idle processes stop; the base is 2 MiB) and loses a little when many functions are warm at once.
