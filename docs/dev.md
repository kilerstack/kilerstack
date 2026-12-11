# kilerstack developer guide

## Layout

```
cmd/kilerstack/          CLI: serve, project create|list|keys|start|stop|delete, token create|list|revoke
cmd/kilerstack-fnd/      supervisor of the builtin Edge Functions runtime (runs inside the functions image, not on the host)
images/functions/        Dockerfile of ghcr.io/kilerstack/functions (Deno + kilerstack-fnd); scripts/build-functions-image.sh builds it locally
internal/cli/          HTTP CLI commands: db push|import, functions deploy|list|config|secrets, backup, plugin (register themselves)
internal/config/       env settings, pinned image tags
internal/names/        every name derived from the product name; KILERSTACK_LEGACY_NAMES; GROWBASE_* env fallback
internal/dockerx/      docker CLI wrapper (no SDK); refuses names outside ks-<instance>-
internal/pg/           pgx helpers
internal/dbschema/     SQL migration registry + runner (template, meta)
internal/bootstrap/    network, Postgres container, roles, meta DB, kilerstack_template, base layer SQL for non-Supabase images
images/postgres/       own Postgres image (Dockerfile, settings, init, README with the extension table)
internal/project/      project manager, keys, lifecycle hooks, project_env
internal/app/          shared services passed to gateway, admin and features
internal/gateway/      Register(prefix, factory) + gateway (host/path mode, apikey, CORS, REST+Auth proxy)
internal/admin/        Register(pattern, factory) + /api/admin (auth, tokens, projects)
internal/realtime/     Realtime: container glue, and builtin/ (the Go server, KILERSTACK_REALTIME=builtin)
internal/features/     one blank-import file per feature package
internal/server/       `kilerstack serve`
internal/panel/        web UI: html/template + htmx (embedded), no business logic
internal/dbadmin/      admin API: SQL editor, table viewer, extensions
internal/authadmin/    admin API: auth users, SMTP test mail
internal/authbuiltin/  GoTrue inside this process, one API per project (KILERSTACK_AUTH=builtin); code in third_party/auth
third_party/           source of other projects (supabase/auth fork), see third_party/README.md
internal/monitor/      admin API: stats, health, container logs, instance facts
internal/plugin/       plugins (docs/plugins.md): manifest, lint, package, install lifecycle, plugin logins and grants, admin API
internal/logbuf/       last log lines of the kilerstack process (Logs > kilerstack)
e2e/                   supabase-js acceptance tests (Node, node:test)
scripts/               instance-clean.sh
```

Dependencies: stdlib, `pgx/v5`, `golang-jwt/v5`, `gopkg.in/yaml.v3` (plugin manifests). Do not edit `go.mod` for anything else without a reason.

## Instance, ports, data (read this first)

Several agents or developers share one machine and one Docker daemon. Each works in its own **instance**:

| Setting | Meaning | Default |
|---|---|---|
| `KILERSTACK_INSTANCE` | name prefix, `a-z0-9`, max 16 chars | `dev` |
| `KILERSTACK_PORT_RANGE` | ports this instance may use | `8000-8999` |
| `KILERSTACK_DATA_DIR` | files (secrets, later storage) | `./data/<instance>` |
| `KILERSTACK_LISTEN` | gateway + admin address | `127.0.0.1:<first port>` |
| `KILERSTACK_BASE_DOMAIN` | host mode `<ref>.<domain>`; empty = path mode `/p/<ref>` | empty |
| `KILERSTACK_PUBLIC_URL` | origin for path-mode project URLs | `http://<listen>` |
| `KILERSTACK_URL_SCHEME` | scheme for host-mode URLs | `https` |
| `KILERSTACK_ADMIN_PASSWORD` | admin login | generated, stored in `<data>/.admin_password` |
| `KILERSTACK_DB_PASSWORD` | Postgres and role password | generated, stored in `<data>/.db_password` |
| `KILERSTACK_SHARED_BUFFERS` | Postgres `shared_buffers` | `256MB` |
| `KILERSTACK_AUTH` | where GoTrue runs for projects with no mode of their own: `container` or `builtin` | `container` |
| `KILERSTACK_INTERNAL_URL` | how containers reach kilerstack | `host.docker.internal:<port>` on macOS, bridge IP on Linux |
| `KILERSTACK_LEGACY_NAMES` | `growbase`: use the names of the code base before the rename (see below) | empty |
| `KILERSTACK_POSTGRES_IMAGE` | Postgres image; applies when the instance is created (see below) | pinned `ghcr.io/supabase/postgres` tag in `internal/config` |
| `KILERSTACK_SMTP_HOST`, `_PORT`, `_USER`, `_PASS`, `_ADMIN_EMAIL`, `_SENDER_NAME` | shared mail server for every project that has no SMTP of its own (host and `_ADMIN_EMAIL` are required) | unset |
| `KILERSTACK_BACKUP_S3_ENDPOINT`, `_BUCKET`, `_ACCESS_KEY`, `_SECRET_KEY`, `_REGION`, `_PREFIX` | off-server copies of backups to an S3-compatible bucket (see `docs/ops.md`) | unset |
| `KILERSTACK_STORAGE_QUOTA_MB` | storage limit of each project in MB; a project overrides it with `STORAGE_QUOTA_MB` (project_env scope `storage`, see `docs/ops.md`) | no limit |
| `KILERSTACK_FUNCTIONS` | Edge Functions runtime: `container` (shared edge-runtime) or `builtin` (Deno under the kilerstack supervisor) | `container` |
| `KILERSTACK_FUNCTIONS_IMAGE` | image of the builtin runtime (a local build or a mirror) | pinned `ghcr.io/kilerstack/functions` tag |
| `KILERSTACK_REALTIME` | `container` (shared Supabase Realtime container) or `builtin` (Go server in this process, [details](../internal/realtime/README.md)) | `container` |

Rules:

1. Use only your instance, your port range and your data dir.
2. Resource names are `ks-<instance>-*`: network `ks-<i>-net`, Postgres `ks-<i>-db`, volume `ks-<i>-pgdata`, project containers `ks-<i>-<ref>-auth|rest`. Never touch another instance's names.
3. Port layout inside a range: first port = gateway, first + 1 = Postgres (127.0.0.1), first + 4 = Realtime container,
   first + 5 = Edge Functions runtime (falls back to +6..+9, +3, +2 when busy), from first + 10 = two ports per project (rest, auth). All bind to 127.0.0.1.
4. When you finish, run `scripts/instance-clean.sh <instance>`. It removes containers, volumes and the network of that instance.
5. If you change `KILERSTACK_DB_PASSWORD` after the first start, the Postgres volume keeps the old `supabase_admin` password. Clean the instance first.

Known ranges used by the build workflow (the fix workflow used `final` on 39000-39999): core 30000-30999, storage 31000-31999, functions 32000-32999,
ops 33000-33999, realtime 34000-34999, it 35000-35999, panel 36000-36999, cron 38000-38999.

## Legacy names (`KILERSTACK_LEGACY_NAMES=growbase`)

Before the rename the product was called growbase. A server that runs on data from the old code keeps the old names
when you set `KILERSTACK_LEGACY_NAMES=growbase`. The switch is read when the process starts. Any other non-empty value
stops the start with an error, because the wrong names would create a second, empty set of databases.

| Name | Default | Legacy |
|---|---|---|
| Env prefix | `KILERSTACK_*` | `GROWBASE_*` is read when the `KILERSTACK_*` variable is unset or empty (always, with or without the switch) |
| Docker resources | `ks-<instance>-*` | `gb-<instance>-*` |
| Docker labels | `kilerstack.instance`, `.role`, `.ref`, `.cfg`, `.port` | `growbase.*` |
| Meta DB, template DB, Realtime DB | `kilerstack`, `kilerstack_template`, `kilerstack_realtime` | `growbase`, `growbase_template`, `growbase_realtime` |
| Migration table in the meta DB | `kilerstack_migrations` | `growbase_migrations` |
| Request log table in every project DB | `net._kilerstack_request_log` | `net._growbase_request_log` |
| NOTIFY channels | `kilerstack_net`, `kilerstack_cron` | `growbase_net`, `growbase_cron` |
| Realtime tenant host suffix, secret label, token issuer | `realtime.kilerstack.internal`, `kilerstack/realtime/`, `kilerstack` | `growbase` in each |
| Session cookie | `kilerstack_session` | `growbase_session` |
| Postgres `application_name` | `kilerstack`, `kilerstack-storage`, `kilerstack_cron` | `growbase`, `growbase-storage`, `growbase_cron` |

All of them come from `internal/names`. Do not write a product-derived name as a literal anywhere else. Embedded SQL and the
Edge Functions main worker are written with the kilerstack names; `names.Set.Rewrite` turns them into the old text at start-up,
so migration checksums and the config hash of the functions container stay equal and no container is recreated.
Names that are not derived from the product stay as they are: `gb_rt_<ref>` (replication slot), the `gb_*` cookies,
`x-gb-*` headers, `gbt_` token prefix, `GB_FN_*` container variables, `p_<ref>` project databases.

The e2e suite follows the switch: `KILERSTACK_LEGACY_NAMES=growbase npm test` expects `gb-<instance>-*` and the DB `growbase`.
`scripts/instance-clean.sh` also follows it.

## Postgres container log

New Postgres containers start with `PGOPTIONS=-c log_statement=none -c log_min_error_statement=panic`, so the image init script does not log
`ALTER USER ... PASSWORD`. `psql` as `postgres` may set those two parameters (granted in bootstrap). `docker exec ... psql -U <other role>` fails with
`permission denied to set parameter`: pass `-e PGOPTIONS=` or use `-U supabase_admin`.

## Postgres image

`KILERSTACK_POSTGRES_IMAGE` picks the Postgres image of a **new** instance. The default is the Supabase image.
`ghcr.io/kilerstack/postgres` (source: `images/postgres`, see its README for the extension table) is the second choice.
Do not change the image of an instance that already has data: the cluster keeps the roles, extension versions and
locale of the image that made it. To move, back up and restore into a new instance.

The roles, schemas and grants that the Supabase image creates at init live in `internal/bootstrap/sql/image_base.sql`.
The kilerstack image runs that file at init. Bootstrap runs it when the instance uses a non-default image and the
roles are missing. With the default image it runs nothing extra.

Test both modes: `cd e2e && npm test` (default) and `KILERSTACK_POSTGRES_IMAGE=<image> npm test` on a fresh instance.
Build the image locally: `docker build -f images/postgres/Dockerfile -t ks-<instance>-postgres:dev .`.
`scripts/postgres-image-smoke.sh <image> <container>` checks an image without kilerstack.

## Run it

```sh
export KILERSTACK_INSTANCE=core KILERSTACK_PORT_RANGE=30000-30999
go build -o bin/kilerstack ./cmd/kilerstack
./bin/kilerstack project create demo --json     # first run: Postgres init takes ~40 s
./bin/kilerstack serve                          # reconcile + HTTP on 127.0.0.1:30000
```

The first command starts Postgres, sets role passwords, creates the `kilerstack` meta DB and `kilerstack_template`,
then creates the project DB (`p_<ref>`), GoTrue and PostgREST. Every step is idempotent.
`project` commands run in-process against the same instance; they do not need `serve`.

Direct container check (project ports from `project keys <ref> --json`):

```sh
curl -s -X POST 127.0.0.1:<auth_port>/signup -H "apikey: $ANON" -H 'content-type: application/json' \
     -d '{"email":"a@example.com","password":"Passw0rd!x"}'
curl -s 127.0.0.1:<rest_port>/ -H "apikey: $ANON"
```

## Tests

```sh
go vet ./...
go test ./...                                 # unit tests, no Docker
KILERSTACK_IT=1 go test ./internal/project/     # Docker integration test, uses your instance
cd e2e && npm install && npm test             # supabase-js acceptance tests, uses your instance
KILERSTACK_REALTIME=builtin npm test          # the same suite with the built-in Realtime server
scripts/instance-clean.sh core
```

### e2e

`e2e/` runs the real `@supabase/supabase-js` against a real server. The same `KILERSTACK_INSTANCE` and
`KILERSTACK_PORT_RANGE` env as the server select the instance (defaults `dev`, `8000-8999`).

```sh
export KILERSTACK_INSTANCE=core KILERSTACK_PORT_RANGE=30000-30999
cd e2e && npm test                            # all files, one after another
node --test rest-auth.test.mjs                # one file
```

`helpers/server.mjs` builds `bin/kilerstack`, starts `serve` (or reuses a server that already answers `/healthz`),
logs in to the admin API and gives you:

- `startServer()` returns `srv` with `srv.origin`, `srv.admin.request(method, path, body)`, `srv.stop()`.
- `createProject(srv, name)` returns `{ref, url, anonKey, serviceKey, jwtSecret}`. `url` is path mode (`/p/<ref>`).
- `deleteProject(srv, ref)`, `psql(ref, sql)` (via `docker exec`), `psqlReload(ref, sql)` (adds a PostgREST schema reload).

The server starts with `KILERSTACK_BASE_DOMAIN=gb.test`, so host mode works with a `Host: <ref>.gb.test` header and
path mode works too. A feature adds its own `e2e/<feature>.test.mjs` and uses these helpers.

Realtime has three files. `realtime.test.mjs` and `realtime-protocol.test.mjs` run in both modes
(`KILERSTACK_REALTIME=container|builtin`); a few tests of the second file skip themselves in container mode.
`realtime-diff.test.mjs` starts its own server twice (container, then builtin), runs the same realtime-js scenarios
(`helpers/rt-scenarios.mjs`) and compares the events. It needs the server port free. `RT_DIFF_SAVE=1` saves each result
in `e2e/rt-diff-<mode>.json.local`, `RT_DIFF_REUSE=container` skips the container run while you work on the built-in server.
`node bench/realtime-bench.mjs 1000` measures memory with N subscribers and event latency against a running server.
The SMTP sink tests need an address the containers can reach: macOS uses `host.docker.internal`, Linux needs `SMTP_SINK_HOST`.
The test mail endpoint refuses private addresses on a production instance; the e2e server is a local instance, so loopback works there.
Files run one after another (`--test-concurrency=1`): they share one server and one instance.
A test that signs up with a supabase-js client must use a fresh client for anonymous calls,
because the client keeps the session of `signUp`.

## Adding a feature (no edits to bootstrap code)

A feature package registers everything from `init()`:

```go
//go:embed sql/0100_storage.sql
var storageSQL string

func init() {
	// Template: runs on kilerstack_template and on every existing project DB.
	dbschema.Register(dbschema.Migration{ID: "0100_storage", Target: dbschema.Template, SQL: storageSQL})
	// Meta: runs on the kilerstack meta DB (your own tables).
	// dbschema.Register(dbschema.Migration{ID: "0100_storage_meta", Target: dbschema.Meta, SQL: ...})

	gateway.Register("/storage/v1", newGatewayHandler, gateway.SkipAPIKey(isPublicRequest))
	admin.Register("GET /api/admin/projects/{ref}/buckets", newBucketsHandler)
	project.OnProjectCreate(createTenant)   // once, after the project is healthy; error rolls back
	project.OnProjectStart(ensureTenant)    // every start, also at kilerstack boot; must be idempotent
	project.OnProjectDelete(dropTenant)     // before the project DB is dropped
}
```

Then add `internal/features/<name>.go` with `import _ "github.com/kilerstack/kilerstack/internal/<name>"`.
One file per feature avoids merge conflicts.

Migration rules:

- IDs sort lexicographically. Use `NNNN_name`. Core uses `0000_`. Storage `01xx`, realtime `02xx`, functions `03xx`, cron `04xx`, ops `05xx`,
  dbadmin `06xx`, plugins `07xx`.
- SQL must be idempotent. It runs as `supabase_admin` in one transaction (many statements are fine).
- A recorded ID never runs again. Never edit applied SQL; add a new ID.
- Versions live in the meta DB: `kilerstack_migrations` (template and meta) and `project_migrations` (per project).
- A new project copies `kilerstack_template`, so it already has every applied migration.
- Writes to the template and `CREATE DATABASE ... TEMPLATE` run under one lock (`Runner.WithLock`: in-process mutex + Postgres advisory lock). Keep no open connection to the template.

Hooks get `*project.Manager`: `m.Cfg`, `m.Meta` (meta pool), `m.AdminConn(ctx, db)` (superuser conn), `m.ProjectEnv`, `m.SetEnv`.
Hooks must not call `Create`, `Delete`, `Start` or `Stop`.

## project_env

Table `project_env(ref, scope, key, value)`. Scope `storage` holds `STORAGE_QUOTA_MB` (read per request, no restart). Scope `auth` is passed to GoTrue as env (`GOTRUE_SMTP_*`,
`GOTRUE_EXTERNAL_GOOGLE_*`, `GOTRUE_MAILER_AUTOCONFIRM`, ...). Scope `rest` goes to PostgREST. Scope `functions` is for
edge function secrets. Use `Manager.SetEnv`: it validates the key and recreates the container when the env changed.
kilerstack owns DB URLs, JWT secret, API URL and pool sizes. `SetEnv` rejects those keys.

New projects get `GOTRUE_MAILER_AUTOCONFIRM=true` because no SMTP server exists yet. Create with `--confirm-email` to turn it off.
Create also takes `--site-url` (`GOTRUE_SITE_URL`) and `--redirect-url a,b` (`GOTRUE_URI_ALLOW_LIST`). The panel edits both (Auth > Settings).

Project defaults that kilerstack sets (the env API cannot override the protected ones):

- `GOTRUE_MAILER_URLPATHS_{CONFIRMATION,RECOVERY,INVITE,EMAIL_CHANGE}`: `<API_EXTERNAL_URL path>/verify`, so mail links hit the gateway
  (`/auth/v1/verify` in host mode, `/p/<ref>/auth/v1/verify` in path mode). GoTrue ignores the path of `API_EXTERNAL_URL` for these links.
- `GOTRUE_JWT_ISSUER=<project URL>/auth/v1` (the cloud tokens carry `iss`), `GOTRUE_MAILER_EXTERNAL_HOSTS=<project host>` (no log noise per request).
- `PGRST_DB_MAX_ROWS=1000` (cloud default). `PGRST_DB_SCHEMAS` is checked against `pg_namespace` before it is stored.
  If a changed `rest` or `auth` setting leaves the container unhealthy, `SetEnvs` puts the old values back and returns an error.

SQL rewrite rules (db push, SQL editor, import): `create extension pg_cron|pg_net` is skipped; `ALTER DATABASE postgres SET ...` runs on
the project database through a `DO` block (`cron.RewriteAlterDatabase`).

## API keys

`project.SignKey` makes HS256 keys (`role` anon or service_role, `iss=supabase`, `ref`, 10 years).
A project made with `--jwt-secret` (a Supabase cloud JWT secret) gets new keys that share the secret.
The cloud keys that apps already carry stay valid, because they verify against the same secret.
Gateway code must therefore check the apikey with `project.VerifyKey(secret, key)` (signature + role),
not by string comparison with the stored keys.

## Gateway

`gateway.New` builds a `*Gateway` (an `http.Handler`). Request flow:

1. Resolve the project. Host mode: `Host: <ref>.<KILERSTACK_BASE_DOMAIN>`. Path mode: `/p/<ref>/...`. Both work at once when a base domain is set.
   The server sends project hosts to the gateway only, never to `/api/admin`.
2. CORS: the gateway answers preflight (no apikey, no project lookup) and sets `Access-Control-Allow-Origin: *` and
   `Access-Control-Expose-Headers` on every response. The proxy deletes any `Access-Control-*` header from upstream.
   A feature handler must not set its own CORS headers.
3. Load the project (2 s cache; start, stop and delete hooks clear it). Not found: 404. Not running: 503.
4. Match the longest route prefix: `/rest/v1` (PostgREST), `/auth/v1` (GoTrue), then registered features.
   `/storage/v1`, `/functions/v1`, `/realtime/v1` without a handler answer 501.
5. Check the apikey (header `apikey` or `?apikey=`) with `project.VerifyKey`: signature and role `anon` or `service_role`.
   Missing or bad: 401 with a Kong-like JSON body. `/auth/v1/verify|callback|authorize` and any request your
   `SkipAPIKey` predicate accepts skip this step.
6. No `Authorization` header: add `Bearer <apikey>`.
7. Call the handler with a copy of the request whose path has the `/p/<ref>` part removed (it still starts with the
   feature prefix). The proxy strips `/rest/v1` or `/auth/v1`, removes `apikey` from the query, and sets `X-Forwarded-*`.
   It passes WebSocket upgrades. Percent-encoded paths stay encoded (`RawPath`).

GoTrue gets `API_EXTERNAL_URL = <project URL>/auth/v1`, so e-mail links and OAuth callbacks come back through the gateway.
Behind Caddy on the same host, `X-Forwarded-*` from a loopback peer is trusted; from any other peer it is overwritten.

## Admin API

`internal/admin`. Every route needs auth, except `POST /api/admin/login`. Two ways in:

- Session: `POST /api/admin/login {"password"}` sets a server-side session cookie (HttpOnly, SameSite=Lax; name
  `__Host-kilerstack_session` on TLS, `kilerstack_session` on plain HTTP) and returns `csrf_token`. Writes need header
  `X-CSRF-Token` and, when `Origin` is present, the same host. After 5 wrong passwords an IP is locked for 15 minutes (429 + `Retry-After`).
  Every login takes at least 300 ms. Sessions live in memory (12 h; a restart logs everybody out).
- Token: `Authorization: Bearer gbt_...`. Create with `kilerstack token create <name>` or `POST /api/admin/tokens`. Only the sha256 is stored.

The panel should use `admin.SharedAuth()` (`CheckPassword`, `StartSession`, `Authenticate`, `EndSession`) and not build a second login.

| Route | What |
|---|---|
| `GET /api/admin/info`, `GET /session`, `POST /logout` | instance info, who am I, log out |
| `GET /projects` | list (no keys). A failed background create shows `status: error` + `error` |
| `POST /projects` `{name, ref?, jwt_secret?, confirm_email?}` | start a create. 202 at once; `?wait=true` waits (201) |
| `GET /projects/{ref}` | detail + container states; poll it while `status` is `creating` |
| `GET /projects/{ref}/keys[?secret=true]` | url, anon key, service_role key, optional JWT secret |
| `POST /projects/{ref}/start`, `/stop` | 204 |
| `DELETE /projects/{ref}?confirm=<name or ref>` | 204. Without `confirm`: 400 |
| `GET /projects/{ref}/env/{scope}` | scope `auth`, `rest`, `functions`. Secret values (`*PASS*`, `*SECRET*`, `*TOKEN*`, `*KEY*`) come back as `""` with `secret: true` |
| `PUT /projects/{ref}/env/{scope}` `{set:{K:V}, delete:[K]}` | one change, one container restart (`Manager.SetEnvs`) |
| `GET /projects/{ref}/logs?service=auth\|rest&tail=200` | container log lines |
| `GET/POST /tokens`, `DELETE /tokens/{id}` | admin tokens (the token value shows once, at create) |

Add a route from `init()` with `admin.Register("GET /api/admin/...", factory)`. Use `admin.WriteJSON`, `admin.WriteError`,
`admin.ReadJSON`, `admin.PrincipalFrom`. Auth runs before your handler.

## Docker notes

- Images are pinned in `internal/config`. Upgrade only together with an e2e run.
- Every container runs with `--log-opt max-size=10m --log-opt max-file=3` and `--restart unless-stopped`.
- Containers get a `kilerstack.cfg` label (hash of image, env, ports). A changed hash recreates the container on start/reconcile.
- Linux: a container cannot reach the host's 127.0.0.1. `serve` also listens on the Docker bridge gateway of the instance
  network. Containers call kilerstack at `KILERSTACK_INTERNAL_URL`; `Config.InternalBaseURL(gatewayIP)` computes the default.
- Connection budget: PostgREST pool 3, GoTrue pool 3, Postgres `max_connections=150`.

## Panel

`internal/panel` serves everything that is not `/p/<ref>`, `/healthz` or `/api/admin/` (see `internal/server`).
Project hosts (`<ref>.<base domain>`) go to the gateway only, so function code on a project host cannot reach the panel.

- Stack: `html/template` + htmx 2 (`static/htmx.min.js`, vendored, BSD-0) + `static/app.js` (about 150 lines) + `static/app.css`. No Node build. All files are embedded.
- Login uses `admin.SharedAuth()`: one password, one session store, one lockout (5 wrong passwords, 15 min per IP), one CSRF token.
  The session cookie is `__Host-kilerstack_session` on TLS (no `Domain`). Forms carry `_csrf`, htmx sends `X-CSRF-Token`
  (from `<meta name="csrf">`). Login has its own double-submit token (`gb_lc`).
- The panel does not copy logic. Actions call the admin API in-process (`admin.Call`, `admin.ServeLocal`). Missing parts
  became admin routes: `dbadmin`, `authadmin`, `monitor`, `POST /projects/{ref}/rotate-keys`, `?kind=pre-delete` on backups.
- CSP is `default-src 'self'` without inline script or style and without `unsafe-eval`. Do not add `style=` attributes,
  inline `<script>`, `hx-on`, `hx-vals='js:...'` or trigger filters. Polling pauses in `app.js` (`data-poll`).
- Every htmx element names its `hx-target` (the body default is `#main`). A request that targets a region gets the
  template `frag-<id>` of its page; a menu click (boosted) gets `main` plus out-of-band menu and top bar.
- Long jobs (create, delete, backup, restore, import) run in goroutines (`jobs.go`) and the page polls `/jobs/<kind>/<ref>`
  or a tab endpoint. State is in memory: a restart of kilerstack forgets a running job (the work itself may continue).
- Headers: the handler wrapper (`triggerWriter`) adds `HX-Trigger` just before the status line. `c.Trigger` and `c.Toast` work before
  `c.W.WriteHeader(204)`. A header set after the write is lost.
- Menus (`<details class="menu">`) are `position: fixed` and placed by `app.js`, so a table cell or scroll box cannot clip them.
  Esc and a click outside close them. A poll (`data-poll`) skips its refresh while a menu inside it is open.
- Dangerous SQL (`dbadmin.DangerItems`) asks first: DROP, `ALTER TABLE ... DROP COLUMN|CONSTRAINT`, TRUNCATE, DELETE/UPDATE without a filter
  or with `WHERE true`, `DO` blocks and data-changing CTEs. The dialog title names the action.
- Test: `go test ./internal/panel`, and `cd e2e && node --test panel.test.mjs ux-audit.test.mjs`.

## Panel module pattern

The shell (top bar 48 px, icon rail 48 px, context sidebar 240 px, content) is built in `Render`. A module never edits
`panel.go`, `layout.html` or `routes.go`. It registers itself from `init()` in its own files.

```go
// tables_module.go
func init() {
	RegisterModule(Module{
		ID: "tables", Label: "Table Editor", Icon: "table", Order: 20, Key: "t", Path: "/projects/{ref}/tables",
		Sidebar: []Group{{Title: "Manage", Items: []Item{{Label: "Tables", Path: "/projects/{ref}/tables", Badge: ""}}}},
	})
	RegisterRoutes(func(r *Router) {
		r.Proj("GET /projects/{ref}/tables", r.P.tablesPage) // r.Page = no project, r.Dev = LOCAL only
	})
	RegisterCommand(Command{ID: "tables:new", Label: "New table", Path: "/projects/{ref}/tables?new=1", Project: true})
}
```

A handler calls `c.newView(title, "<module ID>")` and `c.Render("<page>", v)`. `View.Nav` selects the active rail icon and sidebar.

### Registry API (`modules.go`)

| Call | Use |
|---|---|
| `RegisterModule(Module{ID, Label, Icon, Order, Path, Global, Key, Sidebar, SidebarFunc})` | rail icon + context sidebar. `{ref}` in paths. `SidebarFunc(c)` builds groups per request. A new hundred in `Order` draws a divider |
| `RegisterRoutes(func(r *Router))` | `r.Page` (session), `r.Proj` (session + `{ref}`), `r.Dev` (LOCAL only, 404 in production) |
| `RegisterCommand(Command{ID, Label, Group, Path, Action, Keys, Project})` | Cmd/Ctrl+K entry. `Action` fires the window event `gb:command` |
| `RegisterSheet(name, func(c) *SheetView)` | shell sheet that opens on any page with `?sheet=<name>` |
| `RegisterIcon(name, svgInner)` | add a 24x24 stroke icon; use `{{icon "name"}}` |
| `RegisterScript("x.js")` | own JS file from `static/`, loaded on every full page |

The rail order today: Home 10, Table Editor 20, SQL Editor 30 | Database 110, Authentication 120, Storage 130, Edge Functions 140,
Realtime 150, Plugins 160 | Advisors 210, Logs 220, Settings 230. Pages without a module (Projects) show only the top bar and content.
The context sidebar can be replaced per page: define `{{define "sidebar-body"}}` in the page template (for example a table list).

### Shared behavior (`static/a11y.js`, `gzip.go`)

- `a11y.js` is loaded on every full page after `app.js`. It moves focus to the page heading after a menu click, gives `details.menu` with
  `role=menu` the arrow-key model, makes radio groups and the log list use one tab stop, names data tables, fades scrollable strips and
  disables a submit button that lives outside its form (`form="id"`). A new menu needs `role=menu` and `role=menuitem*` and nothing else.
- A table that sits in `.tbl-wrap` must not hold absolutely positioned content outside the wrapper: `.tbl-wrap` is `position: relative`
  so `.sr` labels do not widen the page.
- Do not set `style="..."` in a template and do not copy a `style` attribute with script (CSP `style-src 'self'`). Use a class or CSSOM (`el.style.left = ...`).
  `htmx.config.attributesToSettle` leaves `style` out for the same reason.
- `withGzip` compresses text answers. Static files carry an `ETag`; `?v=<build>` makes them `immutable`.
- A button or link that holds a user value in a query string uses `{{.Value}}` in `href` (html/template escapes it once). `{{esc .Value}}` is only for
  plain attributes such as `hx-get`. Never put `?{{...}}` in a template: build the whole address in Go.
- Panel code that runs SQL as `postgres` for its own forms (`runDDL`) posts to `sql/exec` (one transaction) with `elevate: true`. The SQL editor does not: a permission error offers
  `Run as supabase_admin` after the reader confirms. `dbadmin/sql_guard.go` holds the budget, the early stop and the role check.

### File prefixes (parallel work, no conflicts)

A module owns every Go file and template whose name starts with its prefix (`<prefix>_*.go`, `<prefix>_*.html`; a bare `<prefix>.go` also counts).
Files `templates/shared_<prefix>*.html` are partials that every page can use (a sheet that several pages open).

| Prefix | Module | Wave 1 agent | Files today |
|---|---|---|---|
| `tables_` | Table Editor | W1 | `tables.go`, `templates/tables.html` |
| `sql_` | SQL Editor | W2 | `sql.go`, `sql_results.go`, `templates/sql.html` |
| `home_`, `projects_`, `settings_`, `connect_` | Home, Connect, Projects, Settings | W3 | `projects.go` (list + overview), `settings.go`, `connect_sheet.go`, `templates/home_*.html`, `projects.html`, `settings.html`, `shared_connect.html` |
| `auth_` | Authentication (+ policy editor) | W4 | `auth_users.go`, `auth_config.go`, `templates/auth.html` |
| `storage_`, `functions_` | Storage, Edge Functions | W5 | `storage.go`, `functions.go`, matching templates |
| `database_`, `realtime_`, `advisors_`, `logs_` | Database, Realtime, Advisors, Logs | W6 | `database.go`, `database_extensions.go`, `database_cron.go`, `logs.go`, `realtime_*`, `advisors_*` |
| `plugins_` | Plugins | - | `plugins_*.go`, `templates/plugins_*.html`, `shared_plugins.html`, `shared_plugins_ui.html`, `static/plugins.css`, `static/plugins_ui.js` |
| core (nobody else edits) | shell, components, CSS, JS | W0 | `panel.go`, `shell.go`, `modules.go`, `icons.go`, `funcs.go`, `routes.go`, `jobs.go`, `login.go`, `layout.html`, `components.html`, `app.css`, `app.js` |

Each module also has `<prefix>_module.go` with its `init()`. The Go files `tables.go`, `sql.go`, `storage.go`, `functions.go`, `database.go`, `logs.go`
keep their old names; a module may rename them with `git mv`.
A page key is the template file name without `.html` (`Render("database_cron", v)`). Template names inside a page file (`define`) are private to that page.

### Sheets and URL state

A sheet is a panel from the right. Its state lives in the URL: `?sheet=<name>` (shell sheets), `?new=` or `?edit=` (a page's own sheet).
A page defines `{{define "sheet"}}` and shows it when `.Query.Get "new"` is set:

```html
{{define "sheet"}}{{if .Query.Get "edit"}}
{{template "sheet-open" (dict "Title" "Edit row" "Close" (urlClose .URL))}} ...fields... {{template "sheet-foot"}} ...buttons... {{template "sheet-end"}}
{{end}}{{end}}
```

Open it with a link that has `hx-get` + `hx-target="#sheet-root"` + `hx-push-url="true"` (or `data-sheet-open="<name>"` for shell sheets).
Esc, backdrop and the X close it (`data-sheet-close`); focus stays inside while it is open. A request for `#sheet-root` has `c.SheetOnly()` true:
skip heavy page work then. `urlSet`/`urlClose` build the links. A request with no sheet params for `#sheet-root` is answered empty by the core.
Navigation uses `hx-boost` (history works). Tabs and filters push their URL with `hx-push-url`.

### Component catalog (`templates/components.html`)

Run a LOCAL instance and open `/dev/components` for the live catalog (404 in production). Components that wrap content come in pairs (`X-open` ... `X-close`).

| Component | Template / class |
|---|---|
| Page header (H1 + one line + actions) | `page-head`, `page-head-open` + `page-head-close` |
| Tabs | `tabs` (dict Items, Cur) |
| Toolbar, search field | `toolbar-open` / `toolbar-sep` / `toolbar-fill` / `toolbar-close`, `search-input` |
| Badge, mono label | `badge` (Kind: ok warn danger accent), `mono-label`, class `.mono-label` |
| Empty state (dashed) | `empty-state` (Icon, Title, Text, Label + Href or Dialog) |
| Skeleton | `skeleton` (arg: bar count), `skel` (shows during an htmx request) |
| Sheet | `sheet-open`, `sheet-foot`, `sheet-end` |
| Row menu | `menu-open` / `menu-close` (a `<details class="menu">`, placed by `app.js`) |
| Confirm dialog (typed name) | `confirm-dialog` / `confirm-form` (ID, Title, Body, Confirm, Action, Button, Danger, Fields, Err) |
| Toast | server: `c.Toast(msg, bad)`; client: `gb.toast(msg, bad)` |
| Data table | `.tbl-wrap > table` (35 px rows), `td.act` for the row menu, `pager` |
| Settings card with Save | `scard-open` / `scard-close` (Save wakes up when a field changes) |
| Copy button | `copy` (selector), `copy-text` (literal, icon button) |
| Banner, status dot | `banner`, `status` |
| Policy editor | `policy-editor` with `PolicyEditorData` (`policy_editor.go`) |

Client API for module scripts: `window.gb = {toast, go, openSheet, closeSheet, setTheme, openCommandMenu}`.
Keys: Cmd/Ctrl+K command menu, `?` shortcut sheet, `/` focus the page search (`data-slash`), `g` then a module `Key` (or `p` for Projects).

### CSS variables

`--bg --surface --surface-2 --surface-3 --border --border-strong --text --text-muted --accent --accent-contrast --accent-soft --danger --danger-contrast --warning --success --overlay --radius --sans --mono --topbar-h --rail-w --ctx-w`.
Two themes (dark, light) plus the system setting. The accent is for the main action and the active state only. The choice is stored in `localStorage` (`gb-theme`) and mirrored in the cookie `gb_theme`.
No Supabase name, logo, icon set or brand green. Icons are inline SVG from `icons.go`.

### Environment badge

`KILERSTACK_ENV=production|local` wins. Without it, instance `prod`/`production` or a public https URL (not loopback, not `.test`) means PRODUCTION. Anything else is LOCAL.

### Home, Connect, Settings, Projects, command menu (module W3)

Files: `home_*`, `connect_*`, `settings_*`, `projects_*`, `cmdk_*` (Go), `templates/home_overview.html`, `shared_connect.html`, `shared_keys.html`,
`settings_*.html`, `projects.html`, `static/home.css|home.js|settings.css|projects.css|cmdk.js`. E2E: `e2e/panel-home.test.mjs`.

- **Module CSS.** `RegisterScript("x.css")` puts a `<link>` in the head (names ending in `.css` go to `Shell.Styles`), other names stay `<script>`.
- **Home.** Static page plus three polled fragments: `/projects/{ref}/_home/cards` (status, database, last migration, last backup, Realtime, functions),
  `_home/infra` (CPU, RAM, disk, connections, containers) and `_home/services` (requests per service). A fragment root carries its own `hx-get ... every Ns`.
- **Request counters.** `internal/gateway/stats_counter.go`: one ring of 60 one-minute buckets per project and service (rest, auth, storage, functions,
  realtime, other), in memory, lost at restart. 4xx = warning, 5xx = error. `gateway.go` records one line after each proxied request.
  Admin route: `GET /api/admin/projects/{ref}/gateway-stats?minutes=15|30|60`.
- **Resources.** `GET /api/admin/resources` (`internal/monitor/monitor_resources.go`): CPU and memory per container (`docker stats`, about 2 s),
  disk of the data dir, connections, DB and WAL size. The panel caches a complete answer for 8 s and runs it detached from the browser request.
- **Connect sheet.** `?sheet=connect[&ctab=framework|direct|curl][&fw=next|vite|expo|node]`. It shows the anon key masked (Reveal/Copy), a real `.env`
  snippet with the anon key, and a `psql` string with the placeholder `[YOUR-DB-PASSWORD]`. It never shows the service_role key, the JWT secret or the DB password.
- **Keys.** `GET /projects/{ref}/_key/{anon|service}`: `?mask=1` is the masked row, no `mask` reveals the key (the row hides itself after 30 s), `?raw=1` for Copy.
  Reveal and copy are written to the kilerstack log (`panel: api key revealed|copied`).
- **Settings.** `/projects/{ref}/settings[/infrastructure|/data-api|/api-keys|/jwt|/database|/vault]`, instance page at `/settings`.
  Data API saves `PGRST_DB_SCHEMAS`, `PGRST_DB_MAX_ROWS`, `PGRST_DB_EXTRA_SEARCH_PATH` in `project_env` (scope `rest`); the admin API restarts PostgREST
  and restores the old values when it does not come up. Rename: `PATCH /api/admin/projects/{ref}`. Vault list: `GET /api/admin/projects/{ref}/db/vault` (names only).
- **Projects.** State in the URL: `?q= &status= &sort= &view=grid|list` (the view is also kept in the cookie `gb_pview`). The usage card polls `/projects/_usage`.
- **Command menu.** `app.js` fires `gb:cmdk-open` when the menu opens and exposes `gb.cmdkAdd(items)`. `cmdk.js` adds recent pages (localStorage `gb-recent`)
  and tables and functions from `GET /projects/{ref}/_cmdk`. Commands with the same `ID` appear once.
  Keys: `Ctrl/Cmd K`, `?`, `G` then a module letter, `O` then `C` (Connect), `/` (page search). The list is written on Settings > Instance.

### SQL editor (module `sql`)

Files: `internal/panel/sql*.go`, `templates/sql.html`, `static/sql.js`, `static/sql.css`; admin API in `internal/dbadmin/sql_*.go`.

- Pages (one template, `sqlPage.Mode`): `/sql` (tabs), `/sql/templates`, `/sql/examples`, `/sql/activity`. `?id=` opens a saved query,
  `?template=`, `?example=`, `?history=`, `?sql=`, `?new=1` open a new tab. The query list is the context sidebar: the page overrides the
  `sidebar-body` block, and actions refresh it with an out-of-band swap of `#sqlbar-lists`.
- The editor is a transparent `<textarea>` over a highlighted copy (`sql.js` tokenizer, no dependency). Tabs, drafts and the
  Run as / Row limit choices live in `localStorage` (`gb-sql-tabs:<ref>`, `gb-sql-prefs`); saved queries and history live in the meta DB
  (`sql_snippets`, `sql_history`).
- Run: `POST /api/admin/projects/{ref}/sql/exec {sql, role, user_id, limit, run_id, rollback}`. The script runs in ONE transaction
  (`SET LOCAL ROLE` + claims via `set_config(..., true)`), then COMMIT, or ROLLBACK on a dry run or an error. Statements that cannot run
  in a transaction (VACUUM, CREATE INDEX CONCURRENTLY, COMMIT, ...) make the script run statement by statement; roll back is refused then.
  `SET ROLE`, `RESET ROLE` and `SET SESSION AUTHORIZATION` are refused when Run as is not postgres. This is not a security boundary: the
  connection is a superuser one and the editor is an admin tool.
- Row limit: 100, 500, 1,000 or none. None still keeps at most 50,000 rows (`dbadmin.MaxExecRows`). `POST /sql/run` of the old API still works.
- Running queries: `GET sql/activity` (pg_stat_activity of the project DB) and `POST sql/activity/cancel {pid, terminate}`
  (`pg_cancel_backend` or `pg_terminate_backend`, only for client sessions of this database). The panel asks first.
- Test: `go test ./internal/panel ./internal/dbadmin`, `cd e2e && node --test panel-sql.test.mjs`.

## Authentication module (`auth_*`, `policies_*`)

Screens under `/projects/<ref>/auth/`: users (`?edit=<id>` sheet), emails (`templates`, `templates/<slug>`, `?tab=smtp`), policies, providers
(`?edit=<key>` sheet), sessions, rate limits, multi-factor, URL configuration, attack protection, hooks, audit logs.
`/auth/settings` and `/auth/smtp` still answer (old addresses).

- **Settings cards.** `auth_settings.go` holds one `cardDef` per card: fields, GoTrue env names, validation. `POST /auth/config/<card>` saves a card
  (one `project_env` write, one GoTrue restart). A new setting is one `fieldDef`. Checked on GoTrue v2.199 with a running container
  (`GOTRUE_MFA_*`, `GOTRUE_PASSWORD_*`, `GOTRUE_EXTERNAL_EMAIL_MAGIC_LINK_ENABLED`, `GOTRUE_EXTERNAL_ANONYMOUS_USERS_ENABLED`, `GOTRUE_DISABLE_SIGNUP`,
  `GOTRUE_SESSIONS_*`, `GOTRUE_RATE_LIMIT_*`, `GOTRUE_SECURITY_*`, `GOTRUE_MAILER_NOTIFICATIONS_*`, `GOTRUE_HOOK_*`).
  Not offered because the names are unconfirmed on this version: "require current password", "limit AAL1 duration", a sign-ups and sign-ins rate limit
  (`GOTRUE_RATE_LIMIT_OTP` is offered instead).
- **Secrets** are never read back. `GET /projects/{ref}/env/auth` hides a value when the key ends in a secret word (`_SECRET`, `_PASS`, `_KEY`, `_TOKEN`...).
  Keys that end in `_ENABLED`, `_LENGTH`, `_INTERVAL`, `_REFRESH`, `_URI`... are plain settings (`admin.isSecretKey`).
- **Client IP.** `project.authSpec` sets `GOTRUE_RATE_LIMIT_HEADER=X-Forwarded-For` for every project. The gateway always sets that header (the peer address, or the
  Caddy chain when the peer is loopback). Without it GoTrue limits by the gateway address, one bucket for every user, and with a header name but no value it skips the limit.
  `off` in `project_env` removes it (Rate Limits > IP address forwarding).
- **E-mail templates.** GoTrue takes a URL, not text. kilerstack stores the text in the meta table `auth_email_templates`, serves it at `/p/<ref>/_tpl/<slug>`
  (gateway route, no apikey, GET only) and sets `GOTRUE_MAILER_TEMPLATES_<KIND>=<KILERSTACK_INTERNAL_URL>/p/<ref>/_tpl/<slug>?v=<unix>` plus
  `GOTRUE_MAILER_SUBJECTS_<KIND>`. The `v` changes on every save because GoTrue caches a template by URL. The preview is a page of its own
  (`.../templates/<slug>/preview`) with its own CSP (`sandbox`, `default-src 'none'`).
- **Policy editor.** SQL building and checks live in `dbadmin` (`policies_sql.go`, `policies_api.go`): names are quoted, USING and WITH CHECK must be one
  expression (no `;`, comments, dollar quoting, unbalanced parentheses) and run through the extended protocol, which refuses a second command.
  Any page embeds it with `{{template "policy-editor" .PolicyEditor}}` (`policy_editor.go`, `templates/shared_policies.html`):

  ```go
  d.PolicyEditor = c.NewPolicyEditor(PolicyTargetStorage, "storage", "objects") // roles, tables, templates filled in
  // or the bare contract: &PolicyEditorData{Ref: ref, Schema: "storage", Table: "objects", Target: "storage", Templates: PolicyTemplates("storage")}
  ```

  `FormAction` can stay empty: the form posts to `/projects/<ref>/policies/save` and the browser returns to the page it came from (`HX-Current-URL`).
  Other routes: `policies/preview`, `_form` (template picked), `_delete`, `delete`, `_rls`, `rls`, `auto-rls`.
- **Tests.** `e2e/panel-auth.test.mjs` (with `e2e/helpers/smtp-sink.mjs`, a fake SMTP server). Mail tests need the auth container to reach the host
  (`host.docker.internal`; set `SMTP_SINK_HOST` for another name).

### Storage and Edge Functions screens

- Files: `internal/panel/storage_*.go`, `templates/storage_*.html`, `static/storage.{css,js}`. URLs: `/storage` (bucket list), `/storage/buckets/<id>?path=&search=&sort=&view=&edit=<file>` (explorer, `edit` opens the preview sheet), `/storage/policies`, `/storage/settings`.
- Functions: `internal/panel/functions_*.go`, `templates/functions_*.html`, `static/functions.{css,js}`. URLs: `/functions`, `/functions/new`, `/functions/secrets`, `/functions/logs`, `/functions/<slug>[/logs|/code|/settings]`, `?new=test` opens the Test panel.
- A module loads its own stylesheet with a `<link>` at the top of its `main` template. No core edit needed.
- Policies on storage tables use the `policy-editor` partial. The page also offers templates that run after a SQL preview.
- E2E: `cd e2e && node --test panel-storage.test.mjs panel-functions.test.mjs`.

## Database, Advisors, Logs and Realtime screens (W6)

Files: `internal/panel/{database_*,backups,cron_page,extensions_page,advisors_*,logs,realtime_*}.go`, `templates/` with the same prefixes
(`shared_database.html` holds partials), `static/db_obs.css`, `database_graph.js`, `logs_page.js`, `realtime_inspector.js`.
Core change: `RegisterStyle(name)` (modules.go, shell.go, layout.html) loads a module CSS file on every full page.

New admin routes (all under `/api/admin/projects/{ref}`, files `internal/dbadmin/database_*.go`, `advisors_*.go`, `internal/monitor/logs_entries.go`, `internal/realtime/{settings,inspector}_admin.go`):

| Route | What |
|---|---|
| `GET db/catalog/{tables,columns,graph,functions,function,triggers,types,indexes,publications,roles,settings,policies}` | direct catalog SQL |
| `POST/DELETE db/catalog/{function,triggers,types,indexes,policies}`, `PUT db/catalog/triggers/enable`, `PUT db/catalog/publications/{name}[/tables]` | DDL from validated, quoted identifiers |
| `GET advisors?kind=security\|performance` | 17 SQL rules (`advisors_rules.go`), findings with level, entity, fix SQL |
| `GET advisors/query-stats`, `POST advisors/query-stats/{reset,enable}` | pg_stat_statements |
| `GET /api/admin/logs/entries` | timestamped lines, level, text filter, 48-bucket histogram (`since=1h` or RFC 3339) |
| `GET/PUT realtime/settings` | tenant limits; overrides live in meta table `realtime_settings` and are applied at every tenant registration |
| `POST realtime/token` | key for the Inspector: postgres (service key), anon, authenticated (1 h user JWT) |

Log detail and Realtime sheets use `?edit=<id>` because the core only knows `sheet`, `new` and `edit` as sheet state.
Policy POST (`/realtime/policies`) reads the usual editor fields (`name`, `command`, `roles`, `using`, `check`, `behavior`) and refuses `;`, comments and unbalanced quotes in expressions.
Tests: `cd e2e && node --test panel-db.test.mjs panel-advisors.test.mjs`.

## Plugins (`internal/plugin`)

The standard is [plugins.md](plugins.md), the operator guide [ops.md](ops.md#plugins). Files:

| File | What |
|---|---|
| `manifest.go`, `validate.go`, `perm.go`, `semver.go`, `settings.go`, `names.go` | manifest types, strict YAML (unknown keys), every format check, permission parsing and diff, names |
| `package.go`, `lint.go` | package limits, safe tar.gz extraction, `Load` (lint without a server), deterministic `Pack`/`PackFS` |
| `catalog.go`, `../../plugins/` | catalog sources (embedded, `KILERSTACK_PLUGINS_DIR`, `KILERSTACK_PLUGIN_CATALOG_URL`), `BuildIndex`, SHA-256 check |
| `pages.go` | declarative pages: block SQL as the plugin login, read-only, block JSON |
| `ui.go`, `uischema.go`, `ui_users.go` | server-driven pages: the ui route (calls the function with `functions.CallOwned`, limits, signed state), the strict schema of the component catalog, the user picker search |
| `login.go`, `grants.go`, `triggers.go`, `dbrun.go` | plugin login, schema, grants and row policies, triggers and cron jobs, SQL run as the login |
| `store.go`, `sql/0710_plugins_meta.sql` | meta tables `plugins`, `plugin_migrations`, `plugin_settings` |
| `sql/0700_plugins_guard.sql` | template: event trigger `plugin_trigger_guard`, `net` schema taken from PUBLIC |
| `install.go`, `update.go`, `lifecycle.go` | install (with rollback), update, disable/enable, uninstall, health, settings, secrets |
| `admin.go`, `../cli/plugin*.go` | admin API and CLI (`plugin_new.go`: scaffold; `plugin_dev.go`: the watch loop) |
| `backup.go` | the plugin part of backups and the two-pass restore |
| `service.go` | hooks: functions owner env, cron job login, project start/delete, backup part |

Rules:

- SQL that a plugin wrote never runs on a superuser connection. Use `withLogin` (the plugin login); `withAdmin` is for
  kilerstack's own DDL (grants, triggers, cron rows, schema), and must never write into plugin tables.
- Other packages know plugins only through small hooks: `functions.SetOwnerEnv` / `DeployOwned` / `CallOwned` (owned
  functions; `OwnerEnv.UIOnly` makes the gateway answer 404 for a ui function),
  `cron.SetJobLogin` (a job runs as its login), `backup.RegisterPart` (archive files, dump loading).
- Tests: `go test ./internal/plugin` (no Docker) and, with the builtin functions runtime,
  `KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<image> node --test plugins.test.mjs` (fixture
  `e2e/fixtures/plugins/notes-demo`). In container mode the file checks only that install is refused.
  `panel-plugins-ui.test.mjs` drives the fixture `ui-demo`, whose ui function uses every component.
- A new component: add its schema to `components` in `uischema.go` (and the sample in `testdata/every_component.json`),
  its view to `internal/panel/plugins_ui.go`, its template to `templates/shared_plugins_ui.html`, its type and builder
  to `plugins/sdk/ui.ts` (then copy `ui.ts` into every ui function: a test compares the copies), and its docs to
  plugins.md. Strings go through html/template only; never `template.HTML` for plugin text.
- `plugins/index.json` is generated: after a change in `plugins/<id>/` run `go run ./cmd/kilerstack plugin index plugins`.
  `TestCatalogIndexFresh` fails otherwise.

### Plugins panel module (`internal/panel/plugins_*`)

| File | What |
|---|---|
| `plugins_module.go` | rail module, sidebar (fixed entries, then one group per installed plugin with its pages), routes, commands |
| `plugins_data.go` | the admin API answers as the panel reads them |
| `plugins_list.go`, `plugins_install.go` | Installed, Catalog, upload, install review and confirm (an upload waits in memory 30 min) |
| `plugins_detail.go` | detail tabs and their actions (settings, secrets, disable/enable, update, uninstall) |
| `plugins_pages.go` | declarative pages: block JSON to template data (`blockViews`), paging and sort in the URL (`p<i>`, `s<i>`, `d<i>`) |
| `plugins_perms.go`, `plugins_markdown.go` | permissions in plain words (display only; the panel cannot import `internal/plugin`), safe Markdown |

Routes under `/projects/{ref}/plugins`: `_catalog`, `_catalog/install?id=`, `_upload`, `_install`, `{id}[/{tab}]`,
`{id}/pages/{page}[?embed=1]` and `{id}/_...` actions. Names that start with `_` never clash with a plugin id.
Tests: `go test ./internal/panel -run 'Plugin|Permission|Markdown'` and `e2e/panel-plugins.test.mjs` (catalog from a
`KILERSTACK_PLUGINS_DIR` fixture directory and a URL catalog served by the test; fixtures `notes-demo`, `pages-demo`).
