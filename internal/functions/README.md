# functions

Supabase Edge Functions for kilerstack.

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
| `functions.go` | State, meta table access, project env, project hooks. |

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

The whole directory is mounted read-only at `/home/deno/functions`. Back it up with the project data.
Secrets are not on disk (only in the meta DB): kilerstack sends `SUPABASE_*` and the secrets with every request in the
internal header `X-Gb-Env` (base64 JSON, max 32 KB in total). The main worker removes it before the function runs.
(The first design said `.env.json`. A file on a bind mount was unreliable on Docker Desktop: the worker sometimes read an
empty file right after a rewrite.)

## Admin API

All routes need the admin session or token (`Authorization: Bearer gbt_...`).

| Route | What |
|---|---|
| `GET /api/admin/projects/{ref}/functions` | List: slug, verify_jwt, version, deployed_at, url. |
| `POST /api/admin/projects/{ref}/functions` | Deploy. Body: tar.gz of a `supabase/functions` tree (max 64 MB). Query: `only=a,b`, `no_verify_jwt=a,b`, `prune=true`. |
| `PATCH /api/admin/projects/{ref}/functions/{slug}` | `{"verify_jwt": false}`. |
| `DELETE /api/admin/projects/{ref}/functions/{slug}` | Remove files and row. |
| `GET /api/admin/projects/{ref}/functions/secrets` | Secret names (never values). |
| `PUT /api/admin/projects/{ref}/functions/secrets` | `{"set": {"NAME": "value"}, "delete": ["NAME"]}`. `SUPABASE_*` is reserved. |
| `GET /api/admin/projects/{ref}/functions/logs?tail=200` | Last lines of the shared runtime (all projects mixed). |

Deploy rules:

- A function is a top-level directory with `index.ts` (or `.tsx .js .jsx .mjs`). Other top-level entries (`_shared`, `deno.json`, ...) are shared files and replace the old ones.
- Every deployed function gets `verify_jwt=true` unless it is in `no_verify_jwt` (like `config.toml` in the Supabase CLI). Use `PATCH` to flip one function without a deploy.
- `only` deploys a subset. `prune=true` removes functions that are not in the archive.
- The archive may be packed at the project root: `functions/` or `supabase/functions/` is found automatically.
- Refused: absolute paths, `..`, links, device files, more than 20000 entries, more than 256 MB extracted. Dotfiles (`.env`, `.git`) are skipped.
- A deploy changes the worker token, so the next request opens a fresh user worker. A secret change does the same.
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

`SUPABASE_URL` is `<KILERSTACK_INTERNAL_URL or host.docker.internal / bridge gateway IP>/p/<ref>`: path mode through the gateway, so it works in host mode too and needs no DNS. The container also gets `--add-host host.docker.internal:host-gateway`. `SUPABASE_DB_URL` uses the `postgres` role and the project database.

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
- User workers cannot read host files (tested: `Deno.readTextFile` answers NotFound), so they cannot read another project's code. But `SUPABASE_DB_URL` carries the cluster-wide `postgres` password, and the container sits on the instance Docker network: a function can open any project database. kilerstack is for your own projects, not for untrusted tenants.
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
