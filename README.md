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

Needs Go 1.27, Docker and these images (pinned in `internal/config`): `supabase/postgres`, `supabase/gotrue`,
`supabase/postgrest`, `supabase/realtime`, `supabase/edge-runtime`.
Edge Functions can run on plain Deno instead of `supabase/edge-runtime`: set `KILERSTACK_FUNCTIONS=builtin`
(see [`internal/functions/README.md`](internal/functions/README.md)).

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

## Contributing

Issues and pull requests are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) first.
Security problems: [SECURITY.md](SECURITY.md). Documentation site: https://kilerstack.github.io
