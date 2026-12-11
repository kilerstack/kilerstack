# kilerstack plugins: the standard

Status: version 1 of the standard. Phase 1a (the plugin core: manifest, lint, install lifecycle, admin API, CLI) and
Phase 1b (the panel module "Plugins", declarative pages, the catalog) are implemented in `internal/plugin`,
`internal/panel/plugins_*` and `plugins/`; operator guide in [ops.md](ops.md#plugins). Phases: [Roadmap](#roadmap).
The [first plugins](#first-plugins) ship in `plugins/`.

A plugin adds one feature to a project (push notifications, remote config, account deletion). The user installs it
from the panel. It does not add Go code to kilerstack: it is a **bundle of things kilerstack already runs**.

## Principles

1. **A plugin is a bundle, not a runtime.** SQL migrations, Edge Functions, cron jobs, settings and a UI description.
   No new process type. (A container "service" plugin can come later, with its own standard.)
2. **The server enforces permissions.** A manifest line that nothing checks is decoration. Every permission below
   maps to a database grant or a runtime flag.
3. **Least privilege by default.** A plugin gets its own schema, its own database login, its own secrets and a network
   list. It never gets the `service_role` key or the project's other secrets.
4. **The UI is data, not code.** A plugin sends the panel a description of a screen. The panel draws it. No plugin
   JavaScript runs in the panel.
5. **Reversible.** Install is one transaction. Uninstall can keep or remove the data. A backup covers a plugin.
6. **For your own projects.** kilerstack is not for untrusted tenants (README). Version 1 plugins are written by the
   operator. A signature and review process for third parties is Phase 3.

## Package layout

A plugin is a directory (or a `.tar.gz` of it):

```
fcm-push/
  kilerstack-plugin.yaml      manifest (required)
  sql/001_init.sql            migrations, applied in file name order
  sql/002_tokens_index.sql
  sql/uninstall.sql           optional: extra cleanup (see Uninstall)
  functions/send/index.ts     one directory per Edge Function, self-contained (no functions/_shared in version 1)
  functions/ui/index.ts       optional: the UI function (see UI)
  README.md                   what it does, the client API (required)
  CHANGELOG.md
  test/health.sql             optional: health check, one `select` that returns true
```

Limits: package at most 5 MB, at most 200 files. Links, absolute paths and `..` are refused; dotfiles are skipped.
Migration names are `[0-9A-Za-z][0-9A-Za-z_.-]*.sql`; they run in file name order.

## Manifest

`kilerstack-plugin.yaml`, schema version 1:

```yaml
# An example of every key. The shipped plugins/fcm-push is simpler.
schema: 1
id: fcm-push                   # [a-z][a-z0-9-]{1,23}; unique in the catalog
name: Firebase Push
version: 1.0.0                 # semver
summary: Send push notifications through Firebase Cloud Messaging.
kilerstack: ">=0.3.0"          # compatible kilerstack versions
requires: []                   # other plugins: [{id: jobs, version: ">=1.0.0"}]

permissions:                   # what the plugin may do (see Permissions)
  - read:auth.users(id,email)
  - net:fcm.googleapis.com
  - net:oauth2.googleapis.com
  - cron

settings:                      # plain settings: a form in the panel, stored per project
  - { key: default_ttl, label: Default TTL (seconds), type: number, default: 3600, min: 0 }
  - { key: topic_prefix, label: Topic prefix, type: text }

secrets:                       # masked in the panel, passed to this plugin's functions only
  - { key: FIREBASE_SERVICE_ACCOUNT, label: Service account JSON, type: json, required: true }

functions:
  - { slug: send, verify_jwt: true }     # deployed as fcm-push-send
  - { slug: ui, verify_jwt: false, ui: true }

cron:
  - { name: prune-tokens, schedule: "0 4 * * *", sql: "select plugin_fcm_push.prune_tokens()" }

triggers:                      # kilerstack creates these; the plugin cannot create triggers itself
  - { table: auth.users, events: [delete], run: plugin_fcm_push.on_user_delete }

exports:                       # SQL functions the app's roles may call (see Exports)
  - plugin_fcm_push.has_device(uuid)

ui:
  pages:                       # see UI
    - { id: overview, title: Push, function: ui }

health: test/health.sql
```

Rules:

- Unknown keys are an error (`kilerstack plugin lint` fails). A typo must not silently drop a permission. Every
  error names the file, the key and, for YAML problems, the line.
- Setting and secret types: `text`, `number`, `boolean`, `select` (with `options`), `json`, `url`. A field has `key`,
  `label`, `type` and may have `help`, `default`, `min`/`max` (numbers), `options` (select), `required`. Setting keys
  are `[a-z][a-z0-9_]{0,39}`, secret keys `[A-Z][A-Z0-9_]{0,39}` (not `SETTING_*`). A secret has no default; a
  required setting needs one.
- `id`: 2-24 characters of `[a-z0-9-]`, starts with a letter, no double or trailing `-`. A function `slug`: the same
  rule, at most 32 characters. `version` is semver. `kilerstack` and `requires[].version` are ranges: comparators
  (`>=`, `>`, `<=`, `<`, `=`, `^`, `~`) joined by spaces or commas, or `*`.
- A cron job needs the `cron` permission. Cron `name` is `[a-z][a-z0-9-]{0,39}`; `schedule` is 5 cron fields or
  `N seconds` (1-59), UTC.
- `exports`: at most 20 signatures `<plugin schema>.<function>(<argument types>)`, lower case and unquoted, types
  only (no argument names): `plugin_revenuecat_sync.is_premium(uuid, text)`.
- `ui.pages`: each page has `id`, `title` and either `function` (a function of the manifest) or `blocks`. Block types
  of version 1: `stats` (`items: [{label, sql}]`), `table` (`source`, `columns`, `page_size`), `markdown` (`text`),
  `alert` (`text`, `level`: `info`, `warn`, `danger`, `ok`). The panel draws them (see [UI](#ui)).

## Names a plugin owns

Everything a plugin creates lives under its id (`<id>`; `_id` is the id with `-` as `_`):

| Thing | Name |
|---|---|
| Database schema | `plugin_<_id>` |
| Database login (per project) | `p_<ref>_pl_<_id>` |
| Edge Function | `<id>-<slug>` |
| Secrets | stored with the plugin; the function sees them as `PLUGIN_<ID>_<KEY>` (upper case, `_`) |
| Cron job | `plugin:<id>:<name>` |
| Setting | read through `plugin_<_id>.setting('key')` and the function env `PLUGIN_<ID>_SETTING_<KEY>` |

A plugin cannot create, alter or drop anything outside its schema: its login has no CREATE right outside it (no
`CREATE SCHEMA`, no `CREATE EXTENSION`, not even trusted ones) and cannot change any role attribute. The e2e test
checks this from inside a plugin function.

Two plugins whose env prefixes overlap (`notes` and `notes-demo`: `PLUGIN_NOTES_` is a prefix of
`PLUGIN_NOTES_DEMO_`) cannot be installed in the same project.

## Permissions

A permission is a string. Version 1 knows these:

| Permission | Effect (enforced by) |
|---|---|
| *(implicit)* own schema | Full rights in `plugin_<_id>` for the plugin login (database grants) |
| `read:<schema.table>[(<columns>)]` | `SELECT` on the table, or only on the listed columns (database grant), and a row policy for the plugin login |
| `write:<schema.table>[(<columns>)]` | `INSERT`, `UPDATE`, `DELETE` (columns: `INSERT`/`UPDATE` on them only, no `DELETE`), `USAGE` on the sequences the table owns, and row policies |
| `net:<host>` | The plugin's functions may connect to this host and no other (Deno `--allow-net`) |
| `cron` | The plugin may register the cron jobs it lists in the manifest |
| `exports:` (manifest key) | `USAGE` on the plugin schema and `EXECUTE` on exactly the listed functions for `anon`, `authenticated`, `service_role` and `postgres` (database grants) |

Not in version 1: storage access, `service_role`, any other schema, creating triggers, running another plugin's
functions. A plugin that needs one of these waits for a new permission in the standard.

Details of the table permissions:

- The table (and listed columns) must exist when the plugin is installed. Names are lower case and unquoted.
- `auth` and `public` are allowed; so is any other schema of the project, except system schemas (`pg_*`,
  `information_schema`, `storage`, `vault`, `cron`, `net`, `realtime`, `supabase_functions`, `_realtime`,
  `extensions`, `graphql*`, `pgbouncer`, `pgsodium*`, `supabase_migrations`) and every `plugin_*` schema.
- Row level security: kilerstack adds a policy for the plugin login per command (`plugin_<_id>_select`, `_insert`,
  `_update`, `_delete`, `USING (true)`). Without it a table with RLS on and no policy (such as `auth.users`) would
  give the plugin no rows, and the permission would be decoration.
- `UPDATE ... WHERE` and `DELETE ... WHERE` read columns: list the table under `read:` too.

### Exports

The plugin schema is closed to everyone but the plugin login. `exports` opens single functions of it to the roles of
the app, for example a check that the app's own RLS policies call:

```sql
create policy "premium rows" on public.lessons for select to authenticated
  using (plugin_revenuecat_sync.is_premium((select auth.uid())));
```

- Each exported function must exist after the migrations, be a plain function (not a procedure or a trigger
  function), be `SECURITY DEFINER`, be owned by the plugin login and pin `search_path` in its definition, to the plugin
  schema, `pg_catalog`, `extensions` and `pg_temp` only: `set search_path = plugin_<_id>, pg_temp`. Otherwise
  install (or update) fails and names the export. The function runs for any caller, so it must run with the plugin's
  rights, never the caller's, and a caller must not be able to swap the objects it resolves.
- kilerstack grants `USAGE` on the plugin schema and `EXECUTE` on these functions only. Tables and every other
  function stay closed: kilerstack takes `EXECUTE` away from `PUBLIC` on all functions of the schema, now and for
  functions the login makes later (default privileges).
- Disable, uninstall and an update that drops an export revoke it. A new export needs approval in an update, like a
  new permission. The install review and the Permissions tab show each one ("Offers SQL functions: ...").
- The guard of [server-side check 5](#server-side-checks) also covers exports: a function of a plugin schema that
  `anon`, `authenticated` or `service_role` can call must keep these properties. A later `CREATE OR REPLACE`,
  `ALTER FUNCTION` or `GRANT` that breaks them is refused.
- Write table names with the schema (`plugin_<_id>.subscriptions`), or end `search_path` with `pg_temp`, so a
  caller's temporary table cannot stand in for a plugin table.

What a plugin function gets in its environment:

- `SUPABASE_URL`, `SUPABASE_ANON_KEY`: the public ones.
- `SUPABASE_DB_URL`: the plugin login. It sees only what the permissions grant. (An isolated function that is not a
  plugin's gets no `SUPABASE_DB_URL` at all.) The database host is on the function's network list.
- `PLUGIN_<ID>_*`: its own secrets and settings.
- **Not** `SUPABASE_SERVICE_ROLE_KEY`, and none of the project's other function secrets.

The user sees the full permission list before the install and can read it again on the plugin page.

## Lifecycle

| Step | What happens |
|---|---|
| **Install** | One transaction in effect. (1) Validate manifest and permissions. (2) Check `kilerstack`, `requires`, the functions runtime, function names and the tables. (3) Create the login and schema. (4) Run the migrations as the plugin login, each file in one transaction. (5) Apply the permission grants. (6) Create the triggers and grant the exports. (7) Deploy the functions. (8) Register cron jobs. (9) Record the install. Any failure rolls back everything and leaves no schema, login, grant, trigger, cron job, function, secret, record or package behind. `dry_run` does (1) and (2) only. |
| **Configure** | The settings and secrets forms. A required secret that is missing keeps the plugin "installed, not ready". |
| **Health check** | Runs `health` and shows green or red on the plugin page. |
| **Update** | Only migrations with a new file name run, all in one transaction; a recorded file with another checksum is refused. Functions are redeployed. More permissions, triggers or exports than installed need approval (`approve_permissions`). A failed migration changes nothing; a failure after the migrations puts the old package, grants, triggers, cron jobs and functions back (the new migrations stay applied and recorded). A permission the new manifest drops is revoked. A lower version is refused. |
| **Disable** | Cron jobs, triggers and exports are removed, functions answer 503. Data stays. |
| **Uninstall** | A backup is taken first. The user picks "keep data" (schema stays, marked orphaned, owned by the login turned into a NOLOGIN role) or "remove data" (`uninstall.sql` as the plugin login, then everything the login owns, the schema and the login). An object outside the plugin that depends on plugin data (a foreign key, a view) blocks "remove data" before anything changes; the error names it. A new install of an orphaned plugin continues from its recorded migrations. |

Migrations are idempotent. A recorded migration never runs again; change history with a new file.

## Server-side checks

These are what makes the permission list true:

1. **SQL runs as the plugin login**, never as a superuser. The login owns its schema only. This covers migrations,
   `uninstall.sql`, the health check, cron jobs, the settings table, and the plugin schema in a restore.
2. **Grants come from the manifest.** kilerstack runs the `GRANT`s itself as superuser after the migrations.
   The plugin cannot grant itself more.
3. **Functions get a per-function environment.** No project-wide secrets, no service key. Phase 0 built this as the
   `isolated` setting and secrets with a function list (`internal/functions/README.md`). An isolated function gets
   `SUPABASE_URL`, `SUPABASE_ANON_KEY` and the secrets that name it. A plugin function is always isolated; it also gets
   `SUPABASE_DB_URL` (the plugin login) and its settings, and only its own `PLUGIN_<ID>_*` secrets.
4. **Network list per function.** The builtin runtime starts the worker with `--allow-net=<hosts>` (`[]`: no network).
   The host of `SUPABASE_URL` is added for an isolated function, and the database host for a plugin function. The gateway signs the list, so a function cannot widen
   it through the runtime port. With a list, `https:` imports are limited to Deno's default import hosts and the list.
   The container runtime cannot do this (the API refuses a list there), so plugins require `KILERSTACK_FUNCTIONS=builtin`.
5. **Triggers are created by kilerstack**, on tables the manifest names, and they call a function in the plugin schema.
   That function must be `SECURITY DEFINER` and owned by the plugin login: the trigger fires for every caller (GoTrue,
   PostgREST roles, postgres), and an invoker function would run plugin code with the caller's rights. Install checks
   it, and an event trigger in every project database (`plugin_trigger_guard`) refuses a later change that breaks it.
   The roles that fire triggers get `USAGE` on the plugin schema and `EXECUTE` on the trigger functions. The same
   event trigger guards [exports](#exports): after function DDL and after `GRANT`, every function of a plugin schema
   that `anon`, `authenticated` or `service_role` can call must be `SECURITY DEFINER`, owned by the plugin login and
   have a pinned `search_path` (`extensions.plugin_export_problem` says why not). No function of a plugin schema is
   executable by `PUBLIC`.
6. **Backups include plugins:** the plugin schema (it is in the project database), the deployed function files and
   the install records. A restore brings the plugin back working. Phase 0 added the function files, rows and settings
   (`<ts>.functions.tar.gz`). Secret values are never in a backup: a restored plugin is "installed, not ready" until its
   required secrets are set again. Phase 1a adds the install records, applied migrations, settings and packages to the
   same archive. A restore loads each plugin schema as the new plugin login (a CHECK or domain of a plugin table runs
   plugin code for every row it loads) and makes grants, triggers and cron jobs again.
7. **No HTTP from SQL.** The pg_net shim granted the `net` schema to PUBLIC. The plugin migration gives it to the
   Supabase roles only (`postgres`, `anon`, `authenticated`, `service_role`, `supabase_functions_admin`), so a plugin
   login cannot send requests around its `net:` list.

Known limits of version 1:

- The plugin login can connect to the cluster's `postgres` database (Postgres grants CONNECT on it to PUBLIC). It
  finds nothing it may use there. The same holds for the functions login of Phase 0.
- Postgres lets a role change its own password. A plugin that does so only locks itself out until kilerstack resets
  the password (at the next project start, or within 5 minutes for functions).
- A superuser who writes to plugin tables (SQL editor, table editor) runs plugin triggers and CHECK functions with
  superuser rights. Treat plugin tables like plugin code: change them through the plugin.
- The builtin runtime lets a function read the files of its project directory, so a plugin function can read the
  source of the project's other functions (never their secrets: those are not on disk).
- Cron jobs a plugin lists run as the plugin login; a job named `plugin:...` that a user makes with `cron.schedule`
  runs as `postgres` like any other user job.

## UI

Two layers share one component catalog.

### Declarative pages

A page in the manifest with no function is a fixed tree. It is enough for status screens:

```yaml
ui:
  pages:
    - id: overview
      title: Overview
      blocks:
        - { type: stats, items: [
            { label: Devices, sql: "select count(*) from plugin_fcm_push.tokens" },
            { label: Sent today, sql: "select count(*) from plugin_fcm_push.log where sent_at > now() - interval '1 day'" } ] }
        - { type: table, source: plugin_fcm_push.log, columns: [sent_at, title, status], page_size: 20 }
```

`sql` in a block runs as the plugin login, read-only. The admin route `POST /api/admin/projects/{ref}/plugins/{id}/pages/{page}`
evaluates the blocks and answers JSON (`ui: 1`); the panel draws that JSON, and Phase 2 reuses the same drawing for the
blocks a UI function returns.

- One statement per block that starts with `select`, `with`, `values` or `table` (extended protocol), in a `READ ONLY`
  transaction that always rolls back, each block in a savepoint (a failing block shows its error; the others still run).
  30 s timeout. A table shows `page_size` rows (default 20, at most 500) with paging and column sort; a cell is cut at
  2000 characters, the whole answer at 512 KB.
- The panel escapes every string of a block and of the SQL results. `markdown` is a safe subset (headings, lists,
  code, bold, italic, links); other HTML shows as text, and a link is kept only for `https:` and panel paths
  (`rel="noopener noreferrer"`).
- A page shows in the plugin's Overview and as a sidebar entry under the plugin.

### Server-driven pages

A page with `function: ui` calls that function for every view and every action:

```
panel  --POST {page, action, values, state}-->  plugin function ui
panel  <--{blocks, state, toast, refresh}----   plugin function ui
```

The panel validates the answer against the catalog schema, escapes every string, and draws it with its own
components (same theme, dark mode, keyboard and screen reader support). An unknown component renders as an error box.
Limits: answer at most 256 KB, at most 10 seconds, rate limit per panel user. The call carries the panel user's name for
the audit log, and a short-lived token that only works for this plugin.

Component catalog, version 1 (`ui: 1` in the answer): **layout** `page`, `section`, `stack`, `grid`, `tabs`, `modal`,
`divider`. **Display** `stat`, `card`, `badge`, `alert`, `markdown` (safe subset), `code`, `json`, `empty`.
**Data** `table` (paging, filter, row actions, `editable` columns), `chart` (line, bar), `log`. **Form** `text`,
`textarea`, `number`, `select`, `toggle`, `date`, `user` (user picker), `secret`. **Action** `button`, `confirm`,
`link` (panel pages and allow-listed hosts only), `download`.

A page can ask for `refresh: 5s`. Anything the catalog cannot draw needs a new catalog component, written in the
panel and available to every plugin.

The SDK (`@kilerstack/plugin-ui`, JSX to JSON) is a convenience. The wire format is plain JSON, so a function can
return it without the SDK.

## Install sources

1. **File:** `kilerstack plugin install ./fcm-push` or a `.tar.gz`, from the CLI or the panel upload.
2. **Catalog:** `index.json` lists `id`, `name`, `version`, `summary`, `permissions`, `sha256` and `size` per plugin.
   The panel catalog page reads it; `POST .../plugins/install-from-catalog {id, version?}` (CLI `plugin install
   <id>[@version]` or `--catalog <id>[@version]`) installs from it through the same code path as a file install. The package is checked
   against its SHA-256 and size before anything is unpacked; a mismatch is refused. Sources:
   - **Built in:** `plugins/` of the kilerstack repository, embedded in the binary (one directory per plugin and
     `index.json`). A Go test fails when `index.json` does not match the directories.
   - **Directory:** `KILERSTACK_PLUGINS_DIR` points at a directory with the same layout. It replaces the built-in
     catalog (tests, development).
   - **URL:** `KILERSTACK_PLUGIN_CATALOG_URL` names an `index.json` on a web server; the packages are next to it at
     `<base>/<id>-<version>.tar.gz`. Off by default. 20 s timeout, index at most 1 MB, package at most 5 MB. When an id
     is in two sources, the higher version wins; the local catalog wins a tie.
3. **Signatures** (Phase 3): ed25519 signature of the package for third-party catalogs.

The index is generated:

```
kilerstack plugin pack <dir> [-o file.tar.gz]    deterministic tar.gz (sorted entries, fixed times, modes and owners); prints its SHA-256
kilerstack plugin index <plugins-dir>            writes <plugins-dir>/index.json from the plugin directories (lints each one)
```

For a URL catalog, run `plugin index` on the directories and `plugin pack` for each plugin, and publish `index.json`
with the packages.

## Client contract

A plugin's `README.md` documents how the app uses it. The usual shapes:

- **Functions are the client API in version 1** (`/functions/v1/<id>-<slug>`). Tables in `plugin_<_id>` are not
  exposed through the REST API.
- **Exports** are for SQL of the app itself (RLS policies, views, its own functions), not for the client.
- **Functions** follow the usual `verify_jwt` rule.

## CLI

```
kilerstack plugin lint <dir|file.tar.gz>                        check the manifest, the layout and the permissions (offline)
kilerstack plugin pack <dir> [-o file.tar.gz]                   deterministic package and its SHA-256 (offline)
kilerstack plugin index <plugins-dir>                           write index.json of a catalog directory (offline)
kilerstack plugin install <dir|file.tar.gz> --project <ref> [--dry-run]
kilerstack plugin install <id>[@version] --project <ref> [--dry-run]           from the catalog (no file or directory of that name)
kilerstack plugin install --catalog <id>[@version] --project <ref> [--dry-run]
kilerstack plugin list --project <ref>
kilerstack plugin info <id> --project <ref>
kilerstack plugin config <id> --project <ref> [--set key=value]... [--reset key]...
kilerstack plugin secret <id> --project <ref> KEY=value | KEY --from-env VAR | KEY --stdin | --unset KEY
kilerstack plugin update <dir|file.tar.gz> --project <ref> [--approve] [--dry-run]
kilerstack plugin disable|enable|health <id> --project <ref>
kilerstack plugin uninstall <id> --project <ref> [--keep-data]
```

Later: `plugin dev` (Phase 2). The admin API mirrors this under
`/api/admin/projects/{ref}/plugins` ([ops.md](ops.md#plugins)). A scoped token with the project can use it; plugin
management is a write, so a read-only token can only list, read, run the health check, read the catalog and read the
declarative pages.

## Panel

The rail module **Plugins** (`g x`; command menu "Plugins", "Install plugin") manages the plugins of the open project:
Installed (status, version, update marker, health), Catalog (cards with the permissions in plain words), Upload a
package, an install review (every permission in plain words with the raw string, functions, cron jobs, triggers,
secrets, settings, migrations, README) and a detail page per plugin with the tabs Overview, Settings, Secrets
(write-only), Permissions (also the grants and network hosts the plugin really has), Migrations, Functions and Danger
zone (disable/enable, update with the permission diff and "Approve new permissions", uninstall keep/remove with the
typed id). Install and update need the builtin functions runtime when the plugin has functions.

## Quality bar

- SQL is idempotent. A function never logs a secret.
- The README lists every permission and why the plugin needs it.
- `health` exists for any plugin that depends on an outside service.
- The plugin has a test: an e2e file that installs it, uses it and uninstalls it.

## Roadmap

| Phase | What | State |
|---|---|---|
| **0. Core prerequisites** | Per-function environment (secrets, withheld service key), per-function network list, functions in backups (install records come with Phase 1) | done |
| **1a. Plugin core** | Manifest, `plugin lint`, install/update/disable/uninstall, plugin login and grants, settings and secrets, triggers, cron, file install, install records in backups, admin API, CLI | done |
| **1b. Panel and catalog** | Panel "Plugins" screen, declarative pages, catalog index and install by id | done |
| **First plugins** | `exports` in the manifest; app-config, account-deletion, revenuecat-sync and fcm-push in `plugins/` | done |
| **2. Server-driven UI** | `ui` function protocol, component catalog, SDK, `plugin dev` | next |
| **3. Third parties** | Signatures, permission approval flow for updates from outside catalogs, review process | only if needed |

## First plugins

They exercise different parts of the standard and ship in `plugins/` as the reference set. Each has an e2e test
(`e2e/plugin-<id>.test.mjs`) that installs it from the embedded catalog and calls its functions with real user JWTs.

| Plugin | Shows |
|---|---|
| **app-config** | No permissions: tables only. Settings as the editor (minimum and recommended versions, maintenance), a public function without JWT (flags with a stable percent rollout, config values), a service_role function for operators |
| **account-deletion** | `read:auth.users(id)` and `write:auth.users`, `cron` with a procedure that commits per user, a request table, approve/reject/delete-now for operators, an anonymous audit |
| **revenuecat-sync** | An incoming webhook checked with a shared secret (constant time), idempotent and order-safe events, `exports` (`is_premium(uuid, text)` for the app's RLS), an outbound refresh call |
| **fcm-push** | Outbound network and a JSON secret (RS256 OAuth with WebCrypto), a device table, a trigger on `auth.users`, cron cleanup, a send log without tokens |

The editable table component and the test-send page wait for the server-driven UI of Phase 2; until then the operator
functions (`app-config-admin`, `account-deletion-admin`, `fcm-push-send`) do that work with the service_role key.

Second wave: `notification-inbox`, `jobs` (a retrying queue the others can require), `feedback`, `audit-log`,
`invite-codes`, `llm-proxy`.
