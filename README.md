# kilerstack

A multi-project backend in Go that `supabase-js` talks to without code changes.

> kilerstack is an independent project. It is not affiliated with or endorsed by Supabase, Inc.
> "Supabase" is a trademark of Supabase, Inc. License: Apache 2.0 (see `LICENSE` and `NOTICE`).

*kiler* (say KEE-ler) is Turkish for "pantry": the place where you keep what your apps need.

Self-host many Supabase-style projects on one small server.
One Postgres cluster, one database per project, GoTrue (auth) and PostgREST (REST) per project,
a gateway on top. Storage (Go, built in), Realtime (one shared container, one tenant per project; or a Go server inside kilerstack with `KILERSTACK_REALTIME=builtin`),
Edge Functions (one shared edge-runtime) and a cron/pg_net shim run on top.

Status: early. All six services, the web panel, the CLI and the e2e suite work, and it runs one production server. Expect rough edges.

Auth can run inside the kilerstack process instead of one GoTrue container per project (`KILERSTACK_AUTH=builtin`, off by default):
[`docs/auth-builtin.md`](docs/auth-builtin.md).

Panel: open the listen address (for example `http://127.0.0.1:8000/`) and sign in with `KILERSTACK_ADMIN_PASSWORD`.

## Web panel

The panel follows the layout of Supabase Studio: top bar with project switcher, icon rail, context sidebar, side sheets and a command menu.
It is plain `html/template` and htmx, embedded in the binary. No Node build, no CDN.

- Screens: Home, Table Editor, SQL Editor, Database, Auth, Storage, Edge Functions, Realtime, Advisors, Logs, Settings.
- `Ctrl K` (`Cmd K` on a Mac) opens the command menu. `?` lists every shortcut. `G` then a letter jumps to a module.
- Table Editor and SQL Editor have a Role selector (`postgres`, `service_role`, `authenticated`, `anon`) to test row level security.
- Light and dark theme. Keyboard and screen reader support (focus moves to the page heading after a menu click, menus use the arrow keys).
- Panel module pattern: [`docs/dev.md`](docs/dev.md).

## Quick start

Needs Go 1.27 and Docker. By default kilerstack pulls these images (pinned in `internal/config`): `supabase/postgres`,
`supabase/gotrue`, `postgrest/postgrest`, `supabase/realtime`, `supabase/edge-runtime`.

Four of them have replacements that live in this repository. Each is off by default and chosen by one setting:

| Setting | Replaces | What you get |
|---|---|---|
| `KILERSTACK_AUTH=builtin` | one GoTrue container per project | GoTrue (a fork in `third_party/auth`) runs inside the kilerstack process, about 3 MB per project |
| `KILERSTACK_REALTIME=builtin` | the Elixir Realtime container | a Go server: lower memory and latency, no rows lost after `SUBSCRIBED` |
| `KILERSTACK_FUNCTIONS=builtin` | the edge-runtime container | a Go supervisor with one Deno process per function, with memory, time and permission limits, and a network list per function |
| `KILERSTACK_POSTGRES_IMAGE` | `supabase/postgres` | `ghcr.io/kilerstack/postgres`, built from the official Postgres image (new instances only) |

Details: [docs/dev.md](docs/dev.md), [docs/auth-builtin.md](docs/auth-builtin.md), `internal/realtime/README.md`, `internal/functions/README.md`.
Edge Functions can run on plain Deno instead of `supabase/edge-runtime`: set `KILERSTACK_FUNCTIONS=builtin`
(see [`internal/functions/README.md`](internal/functions/README.md)). In both runtimes a function can be **isolated**: it
gets only `SUPABASE_URL`, the anon key and the secrets that name it (`kilerstack functions config <ref> <slug> --isolated`).
Project backups include the deployed functions.

**Plugins** add one feature to a project (push, remote config, account deletion) as a bundle of SQL migrations, Edge
Functions, cron jobs, settings and secrets, with a permission list the server enforces: each plugin gets its own
schema and database login, and its functions run isolated with a network list. Manage them in the panel (Plugins:
catalog, install review with every permission, settings, secrets, updates with the permission diff, and the plugin's
own pages: forms, editable tables and charts that a plugin describes as data and the panel draws) or with
`kilerstack plugin lint|pack|index|install|update|uninstall|new|dev`; see [docs/plugins.md](docs/plugins.md)
and [docs/ops.md](docs/ops.md#plugins). Plugin functions need `KILERSTACK_FUNCTIONS=builtin`.

The binary ships four plugins ([plugins/](plugins/README.md)): **app-config** (force update, maintenance mode,
feature flags, remote config), **account-deletion** (store-required in-app account deletion), **revenuecat-sync**
(subscriptions from RevenueCat webhooks, `is_premium()` for RLS) and **fcm-push** (Firebase push notifications).
Install one by its id: `kilerstack plugin install <id> --project <ref>`.

```sh
export KILERSTACK_INSTANCE=dev KILERSTACK_PORT_RANGE=8000-8999
go build -o bin/kilerstack ./cmd/kilerstack

./bin/kilerstack project create myapp        # Postgres + GoTrue + PostgREST for one project
./bin/kilerstack project list
./bin/kilerstack project keys <ref>          # URL, anon key, service_role key
./bin/kilerstack serve                       # gateway and admin API on 127.0.0.1:8000
./bin/kilerstack project delete <ref> --yes
./bin/kilerstack token create cli            # admin API token (Authorization: Bearer ...)

# talk to a running server with the token
export KILERSTACK_URL=http://127.0.0.1:8000 KILERSTACK_TOKEN=gbt_...
./bin/kilerstack db push <ref> ./supabase/migrations
./bin/kilerstack functions deploy <ref> ./supabase/functions
```

### Run with Docker Compose

One command starts the server, Postgres and everything else. It needs a Linux Docker engine (OrbStack works too).

```sh
cp .env.example .env      # set KILERSTACK_DATA_DIR to an absolute path on the host
docker compose up -d      # the first start takes a few minutes
docker compose exec kilerstack kilerstack project create myapp
```

The panel listens on `http://127.0.0.1:8000`. Add `--profile tls` for HTTPS with Caddy.
Details and limits (the Docker socket gives root on the host): [docs/deploy.md](docs/deploy.md).

A new project has no SMTP: password reset and invite mails are not sent until you set SMTP in the panel (Auth > SMTP).
A mobile deep link (`myapp://callback`) works only after you list it as a redirect URL (`--redirect-url` or Auth > Settings).

Use a project from `supabase-js` without code changes:

```js
const supabase = createClient('http://127.0.0.1:8000/p/<ref>', '<anon key>')
```

Acceptance tests (real `supabase-js`): `cd e2e && npm install && npm test`.

Postgres image: the default is `ghcr.io/supabase/postgres`. `KILERSTACK_POSTGRES_IMAGE=ghcr.io/kilerstack/postgres:<tag>`
runs kilerstack's own image instead (new instances only). Details and extension list: [`images/postgres/README.md`](images/postgres/README.md).

Each project gets `http://127.0.0.1:8000/p/<ref>` (path mode) or `https://<ref>.<KILERSTACK_BASE_DOMAIN>` (host mode).
Moving a project from Supabase cloud: [`docs/migrate-from-supabase.md`](docs/migrate-from-supabase.md).
Backups, `db push`, `db import`: [`docs/ops.md`](docs/ops.md).
Running it on a server: [`docs/deploy.md`](docs/deploy.md).
Developer guide, instance and port rules: [`docs/dev.md`](docs/dev.md).
Running on data from the old name (growbase): `KILERSTACK_LEGACY_NAMES=growbase`, see [`docs/dev.md`](docs/dev.md#legacy-names-kilerstack_legacy_namesgrowbase).

## MCP server for AI agents

`kilerstack mcp` runs a Model Context Protocol server on stdio. An agent (Claude Code, Claude Desktop, Cursor, ...) can then
create projects, run SQL, push migrations, deploy functions, manage users and Storage, and take backups, through 69 tools.

```sh
kilerstack token create agent
claude mcp add kilerstack --env KILERSTACK_URL=https://base.example.com --env KILERSTACK_TOKEN=gbt_... -- kilerstack mcp
```

Give an agent a scoped token so the server enforces the limit: `kilerstack token create agent --read-only` (reads only;
SQL runs in a read-only transaction as a non-superuser login) and/or `--project <ref>` (one project only).
`--read-only` on the MCP server offers only tools that change nothing (`run_sql` then accepts `SELECT` only). Destructive tools need
`confirm: true` and `confirm_ref`. Secrets are masked in every result, also in `run_sql` rows (password, secret and token columns). Details and the tool list:
[how-to: MCP server](https://kilerstack.github.io/how-to/mcp) and [`docs/ops.md`](docs/ops.md#mcp-server).

## Client libraries

Supabase client libraries work with kilerstack. There are also small clients without Supabase code
(auth, REST, storage, functions, realtime) in [kilerstack-clients](https://github.com/kilerstack/kilerstack-clients):
TypeScript, Python, Go, Dart, Swift and Kotlin. None is published to a registry yet.
Guides: <https://kilerstack.github.io/clients/>.

## Use of generative AI

Most of this code base was written with AI coding assistants, mainly Claude (Anthropic) through Claude Code.
Commits made with AI help carry a `Co-Authored-By:` trailer that names the model.
`git log --grep "Co-Authored-By: Claude"` lists them. Documentation and tests can contain AI-written text too.

## Contributing

Issues and pull requests are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) first.
Security problems: [SECURITY.md](SECURITY.md). Documentation site: https://kilerstack.github.io
