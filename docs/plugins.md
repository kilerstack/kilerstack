# kilerstack plugins: the standard

Status: design. Version 1 of the standard. Phases and what exists today: [Roadmap](#roadmap).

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
  functions/send/index.ts     one directory per Edge Function (supabase/functions layout)
  functions/ui/index.ts       optional: the UI function (see UI)
  README.md                   what it does, the client API (required)
  CHANGELOG.md
  test/health.sql             optional: health check, one `select` that returns true
```

Limits: package at most 5 MB, at most 200 files.

## Manifest

`kilerstack-plugin.yaml`, schema version 1:

```yaml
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
  - { table: public.profiles, events: [delete], run: plugin_fcm_push.on_profile_delete }

ui:
  pages:                       # see UI
    - { id: overview, title: Push, function: ui }

health: test/health.sql
```

Rules:

- Unknown keys are an error (`kilerstack plugin lint` fails). A typo must not silently drop a permission.
- Setting and secret types: `text`, `number`, `boolean`, `select` (with `options`), `json`, `url`.
- `id`, `version` and every `slug` follow the formats above. `kilerstack` is a semver range.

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

A plugin cannot create, alter or drop anything outside its schema. Install checks this (see Install).

## Permissions

A permission is a string. Version 1 knows these:

| Permission | Effect (enforced by) |
|---|---|
| *(implicit)* own schema | Full rights in `plugin_<_id>` for the plugin login (database grants) |
| `read:<schema.table>[(<columns>)]` | `SELECT` on the table, or only on the listed columns (database grant) |
| `write:<schema.table>[(<columns>)]` | `INSERT`, `UPDATE`, `DELETE` (columns: `INSERT`/`UPDATE` on them only) |
| `net:<host>` | The plugin's functions may connect to this host and no other (Deno `--allow-net`) |
| `cron` | The plugin may register the cron jobs it lists in the manifest |

Not in version 1: storage access, `service_role`, any other schema, creating triggers, running another plugin's
functions. A plugin that needs one of these waits for a new permission in the standard.

What a plugin function gets in its environment:

- `SUPABASE_URL`, `SUPABASE_ANON_KEY`: the public ones.
- `SUPABASE_DB_URL`: the plugin login. It sees only what the permissions grant. (Phase 1. An isolated function of
  Phase 0 gets no `SUPABASE_DB_URL` at all.)
- `PLUGIN_<ID>_*`: its own secrets and settings.
- **Not** `SUPABASE_SERVICE_ROLE_KEY`, and none of the project's other function secrets.

The user sees the full permission list before the install and can read it again on the plugin page.

## Lifecycle

| Step | What happens |
|---|---|
| **Install** | One transaction. (1) Validate manifest and permissions. (2) Check `kilerstack` and `requires`. (3) Create the login and schema. (4) Run the migrations as the plugin login. (5) Apply the permission grants. (6) Create the triggers. (7) Deploy the functions. (8) Register cron jobs. (9) Record the install. Any failure rolls back everything and leaves no schema, login or function behind. |
| **Configure** | The settings and secrets forms. A required secret that is missing keeps the plugin "installed, not ready". |
| **Health check** | Runs `health` and shows green or red on the plugin page. |
| **Update** | Only migrations with a new file name run. Functions are redeployed. Permission changes are shown to the user and need approval. A failed update rolls back to the old version. |
| **Disable** | Cron jobs and triggers are removed, functions answer 503. Data stays. |
| **Uninstall** | A backup is taken first. The user picks "keep data" (schema stays, marked orphaned) or "remove data" (`uninstall.sql`, then `drop schema ... cascade`, then the login). A plugin table that a user table references blocks "remove data" until the user removes the reference. |

Migrations are idempotent. A recorded migration never runs again; change history with a new file.

## Server-side checks

These are what makes the permission list true:

1. **SQL runs as the plugin login**, never as a superuser. The login owns its schema only.
2. **Grants come from the manifest.** kilerstack runs the `GRANT`s itself as superuser after the migrations.
   The plugin cannot grant itself more.
3. **Functions get a per-function environment.** No project-wide secrets, no service key. Phase 0 built this as the
   `isolated` setting and secrets with a function list (`internal/functions/README.md`). An isolated function gets
   `SUPABASE_URL`, `SUPABASE_ANON_KEY` and the secrets that name it.
4. **Network list per function.** The builtin runtime starts the worker with `--allow-net=<hosts>` (`[]`: no network).
   The host of `SUPABASE_URL` is added for an isolated function. The gateway signs the list, so a function cannot widen
   it through the runtime port. With a list, `https:` imports are limited to Deno's default import hosts and the list.
   The container runtime cannot do this (the API refuses a list there), so plugins require `KILERSTACK_FUNCTIONS=builtin`.
5. **Triggers are created by kilerstack**, on tables the manifest names, and they call a function in the plugin schema.
6. **Backups include plugins:** the plugin schema (it is in the project database), the deployed function files and
   the install records. A restore brings the plugin back working. Phase 0 added the function files, rows and settings
   (`<ts>.functions.tar.gz`). Secret values are never in a backup: a restored plugin is "installed, not ready" until its
   required secrets are set again. Phase 1 adds the install records to the same archive.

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

`sql` in a block runs as the plugin login, read-only.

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
2. **Catalog:** `index.json` in the kilerstack repository (`plugins/index.json`), listing id, version, summary and the
   SHA-256 of each package. The panel catalog page reads it. The package is verified against the hash.
3. **Signatures** (Phase 3): ed25519 signature of the package for third-party catalogs.

## Client contract

A plugin's `README.md` documents how the app uses it. The usual shapes:

- **Tables** in `plugin_<_id>` are not exposed through the REST API. A plugin that needs app access exposes
  functions (`/functions/v1/<id>-<slug>`) or a view and RLS in a schema the manifest lists under `expose:` (Phase 1
  adds `expose`, with the RLS the plugin must write).
- **Functions** follow the usual `verify_jwt` rule.

## CLI

```
kilerstack plugin lint <dir>                    check the manifest, the layout and the permissions
kilerstack plugin dev  <dir> --project <ref>    install, then redeploy on every file change
kilerstack plugin install <dir|file|id> --project <ref>
kilerstack plugin list --project <ref>
kilerstack plugin update|disable|enable|uninstall <id> --project <ref> [--keep-data]
kilerstack plugin health <id> --project <ref>
```

The admin API mirrors this under `/api/admin/projects/{ref}/plugins`. A scoped token (PR #3) with the project can
use it; plugin management is a write, so a read-only token cannot.

## Quality bar

- SQL is idempotent. A function never logs a secret.
- The README lists every permission and why the plugin needs it.
- `health` exists for any plugin that depends on an outside service.
- The plugin has a test: an e2e file that installs it, uses it and uninstalls it.

## Roadmap

| Phase | What | State |
|---|---|---|
| **0. Core prerequisites** | Per-function environment (secrets, withheld service key), per-function network list, functions in backups (install records come with Phase 1) | done |
| **1. Plugin core** | Manifest, `plugin lint`, install/update/disable/uninstall, plugin login and grants, settings and secrets, triggers, cron, declarative pages, file and catalog install, install records in backups, panel "Plugins" screen | next |
| **2. Server-driven UI** | `ui` function protocol, component catalog, SDK, `plugin dev` | |
| **3. Third parties** | Signatures, permission approval flow for updates from outside catalogs, review process | only if needed |

## First plugins

They exercise different parts of the standard and ship in `plugins/` as the reference set.

| Plugin | Shows |
|---|---|
| **fcm-push** | Outbound network and secrets, a token table with RLS, a send function, cron cleanup, a test-send page |
| **app-config** | Tables only: minimum app version, maintenance mode, feature flags; an editable table in the panel; a public read function |
| **account-deletion** | `read`/`write` on `auth.users`, a trigger, a request table, an approve button, the store-required deletion flow |
| **revenuecat-sync** | Incoming webhook with signature check, a subscriptions table, an `is_premium(user)` function other tables use in RLS |

Second wave: `notification-inbox`, `jobs` (a retrying queue the others can require), `feedback`, `audit-log`,
`invite-codes`, `llm-proxy`.
