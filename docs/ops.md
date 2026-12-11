# kilerstack ops: migrations, import, backups, CLI

Packages: `internal/migrate` (db push, db import), `internal/backup`, `internal/cli`.
The CLI talks to a running server over HTTP (`/api/admin/*`).

## CLI settings

| Env | Meaning |
|---|---|
| `KILERSTACK_URL` | server origin, for example `https://base.example.com` |
| `KILERSTACK_TOKEN` | admin token (`kilerstack token create <name>` or the panel) |

Local fallback: without `KILERSTACK_URL` the CLI uses `http://127.0.0.1:<first port>`. Without a token it logs in with
`KILERSTACK_ADMIN_PASSWORD` or `<data dir>/.admin_password`.

### Scoped tokens

A token can be limited. The server checks the scope on every request, so a script or an agent with the token
cannot get around it.

```sh
kilerstack token create agent --read-only                 # reads only, every project
kilerstack token create orbit-ci --project <ref>          # one project (repeat --project for more)
kilerstack token create orbit-agent --read-only --project <ref>
kilerstack token list                                     # shows the scope
```

- **Read-only:** GET routes only, without the ones that hand out secrets (`keys`, `env/*`, `auth-env`,
  `functions/secrets`, `plugins/<id>/secrets`, `db/vault`, backup downloads, tokens). `POST .../sql/exec` works: the server runs it as the
  non-superuser login `supabase_read_only_user` in a `READ ONLY` transaction that always rolls back, one statement
  per call (extended protocol), with a 30 s statement timeout. Writes, `COMMIT`, `SET ROLE`,
  `set_config('session_authorization', ...)` and `COPY ... TO PROGRAM` fail. It reads every row (RLS does not apply) and
  ignores the role picked in the request. `POST .../plugins/<id>/health` works too (read-only, as the plugin login),
  and `POST .../plugins/<id>/ui/<page>` without an `action` (viewing a server-driven page; an action answers 403).
  Plugin install, update, settings, secrets, disable, enable, uninstall and ui actions are writes.
- **Projects:** only `/api/admin/projects/<ref>/...` of the listed refs. `GET /api/admin/projects` lists only them.
  Instance-wide routes (create a project, backups by id, `run-all`, logs, tokens) answer 403.
- A scoped token can never list, create or revoke tokens.
- The panel and the admin password always have every right. Tokens made before this change are full tokens.

New sub-commands register from `init()` with `cli.Register(cli.Command{...})`. `cmd/kilerstack/main.go` dispatches to them.

## db push

```sh
kilerstack db push <ref> ./supabase/migrations            # Supabase layout: <version>_<name>.sql
kilerstack db push <ref> complete_scheme_new.sql 006_a.sql 007_b.sql   # any layout, order as given
kilerstack db push <ref> ./supabase/migrations --dry-run  # run in one transaction, list every error, roll back
kilerstack db push <ref> ./supabase/migrations --include-all  # also apply files older than the newest applied version
kilerstack db migrations <ref>                            # applied versions
```

- A directory takes only `<digits>_<name>.sql` files, sorted by version. Other `.sql` files are ignored with a warning.
- A file path takes any name. Version and name for `complete_scheme_new.sql` are both `complete_scheme_new`.
- History goes to `supabase_migrations.schema_migrations (version, statements[], name)`, the Supabase CLI format.
- Order check, as in the Supabase CLI: a pending file whose version is older than the newest applied version stops the
  whole push before anything runs (HTTP 409). `--include-all` (API and MCP: `include_all`) applies it, with a warning.
  Only digit versions take part; `complete_scheme_new.sql` has no place in the order.
- Drift check: a version that is applied on the server but has no file in the push is listed as a warning and in
  `remote_only` of the JSON result. The push goes on.
- Each file runs in one transaction with its history row. The first failing file stops the push; earlier files stay.
- Statements run as role `postgres` with `search_path = "$user", public, extensions`.
  If a statement fails with SQLSTATE 42501, it runs once more as `supabase_admin`. The result lists such statements.
- `BEGIN`/`COMMIT` lines are dropped (kilerstack wraps the file). `CREATE INDEX CONCURRENTLY` runs without `CONCURRENTLY`.
- `create|drop|alter extension pg_cron|pg_net` is skipped with a warning (see `internal/migrate/skipext.go`).
- After a push that applied files: `NOTIFY pgrst, 'reload schema'`.
- The project DB owner becomes `postgres` on the first push (the core clones it as `supabase_admin`).

## Storage quota

One project can fill the shared disk. Set a byte limit per project:

```sh
KILERSTACK_STORAGE_QUOTA_MB=2048        # default for every project; 0 or unset: no limit (read at start)
curl -X PUT $KILERSTACK_URL/api/admin/projects/<ref>/env/storage -H "Authorization: Bearer $KILERSTACK_TOKEN" \
  -d '{"set":{"STORAGE_QUOTA_MB":"500"}}'      # this project only; "0": no limit; {"delete":[...]}: back to the default
```

- Usage is the sum of `metadata.size` in `storage.objects` plus the declared `Upload-Length` of open TUS uploads.
- Checked on upload (before and, without a declared size, after the body), on copy, on TUS create and on every TUS PATCH.
  An upsert counts the new size only.
- Past the limit the answer is 413 `{"statusCode":"413","error":"Payload too large","message":"The project storage quota of N MB is exceeded"}`.
- Soft limit: uploads at the same moment can pass it together, by at most their own size.
- Backups are not counted.

## db import

```sh
kilerstack db import <ref> 'postgres://...cloud...' --dry-run   # report only
kilerstack db import <ref> 'postgres://...cloud...'
kilerstack db import <ref> 'postgres://...cloud...' --clean     # second pass at cutover: replace data
```

The Postgres container of the instance must reach the source URL (`pg_dump` and `psql` run inside it).
The URL passes through the environment of the `docker exec`, never through argv, and is masked in errors.
Create the project with the cloud JWT secret first (`kilerstack project create <name> --jwt-secret S`).

Order of work:

1. Extensions of the source: installed in the project (`present`, `install`, `shim` for pg_cron/pg_net, `unavailable`).
2. Auth tables `users, identities, sessions, refresh_tokens, mfa_*`: column mapping (common columns copy, source-only columns
   are dropped and counted, project-only columns use defaults), `COPY` through a temp table, `ON CONFLICT DO NOTHING`,
   sequences moved. Other auth tables with rows are reported, not copied.
3. `public` and user schemas: `pg_dump -Fc` and `pg_restore --no-owner --role=postgres` inside the container.
4. Triggers on auth tables (for example "create profile on signup") are recreated from the source after the copy.
5. Storage metadata (`buckets`, `objects`) and policies on `storage.*`, when the project DB has the storage tables.
   Object files are not copied.
6. `supabase_realtime` publication members, `cron.job` rows (when the cron shim exists), `schema_migrations`.

`--dry-run` also restores the schema into a scratch database (cloned from the template, dropped at the end) and lists the errors.
`--clean` drops the old public objects and truncates the copied auth tables first.

## Backups

```sh
kilerstack backup run <ref>            # now (kind manual, kept until deleted)
kilerstack backup run --all            # like the nightly run: every project, then prune
kilerstack backup list [<ref>]
kilerstack backup download <id> out.dump [--storage|--functions]
kilerstack backup restore <id> --name NAME [--ref REF] [--jwt-secret S]    # into a NEW project
kilerstack backup delete <id>
kilerstack backup status                    # are the backups current? exit 1 when not
kilerstack backup decrypt <in.enc> <out>    # open an encrypted meta backup (offline)
```

- Files: `<data dir>/backups/<ref>/<UTC timestamp>.dump` (`pg_dump -Fc` of the whole project DB),
  `.storage.tar.gz` (when `<data dir>/storage/<ref>` exists) and `.functions.tar.gz` (when `<data dir>/functions/<ref>`
  exists or the project has plugins, see "Plugins"). Index table `backups` in the meta DB. `backup list` shows the size of each part.
- The functions archive holds the function files and a snapshot of the function rows and settings (`verify_jwt`,
  `isolated`, `net_allow`), which live in the meta DB and are not in the project dump. It holds the secret names
  only, never their values. Download it with `backup download <id> out.tar.gz --functions`.
- `kilerstack serve` runs the nightly backup at 03:00 local time (`KILERSTACK_BACKUP_HOUR`, `KILERSTACK_BACKUP=off` to disable).
- Retention (nightly backups only): newest of each of the last 7 days, newest of each of the last 4 ISO weeks (UTC),
  and always the single newest. Manual backups are never pruned.
- Backups of a deleted project stay and can be restored.
- Restore creates a project, stops it, runs `pg_restore --clean --if-exists` as `supabase_admin` (plugin schemas: as the
  plugin login, see "Plugins"), unpacks the storage archive,
  unpacks the functions archive under the new ref, records the functions with their settings, and starts it. The old
  project does not need to exist. Settings in `project_env` (SMTP, OAuth, function secrets) are not part of a backup.
- After a restore, set the function secrets again (`kilerstack functions secrets set <ref> NAME=value [--functions a,b]`).
  The restore log lists the names. Until then a function runs without them: an isolated function that needs its
  secret is "not ready" (it starts, but the secret is absent).
- Time limits: one dump (and its storage archive) may take `KILERSTACK_BACKUP_TIMEOUT_MIN` minutes (default 120),
  one upload `KILERSTACK_BACKUP_UPLOAD_TIMEOUT_MIN` (default 60). A stuck `pg_dump` then fails instead of blocking every later night.
- A missed run (the server was down at the backup hour) is caught up 10 minutes after the next start.
- Background tasks: other packages add a serve-time goroutine with `server.RegisterBackground(name, fn)`.

### Meta DB backup

The project dumps alone cannot bring back a lost server: the meta DB holds each project's JWT secret and API keys
(every installed app has the anon key built in), `project_env` (SMTP, OAuth, function secrets), admin tokens and the
backup index. Each nightly run (and `backup run --all`) therefore also writes

- `<data dir>/backups/_meta/<UTC timestamp>.meta.dump`: `pg_dump -Fc` of the meta DB;
- `<data dir>/backups/_meta/<UTC timestamp>.globals.sql`: `pg_dumpall --globals-only --no-role-passwords` (cluster roles).

The nightly retention rule applies. With a bucket **and** `KILERSTACK_BACKUP_ENCRYPTION_KEY`, both files go to
`<prefix>/<instance>/_meta/<file>.enc`, encrypted with AES-256-GCM. The bucket never sees the key.

```sh
KILERSTACK_BACKUP_ENCRYPTION_KEY=$(openssl rand -base64 32)   # keep a copy OFF the server (password manager)
```

Without the key the meta backup stays on the server, and `backup status` reports it as a problem.
The key cannot be recovered: lose it and the bucket copies of the meta DB are unreadable.

**Lost server, step by step:**

1. Install kilerstack with the same `KILERSTACK_INSTANCE` and bucket settings.
2. Download the newest `_meta/*.meta.dump.enc` and `*.globals.sql.enc` with any S3 tool.
3. Decrypt them: `KILERSTACK_BACKUP_ENCRYPTION_KEY=... kilerstack backup decrypt meta.dump.enc meta.dump`.
4. Stop kilerstack. Load the roles, then replace the meta DB:
   `psql -U supabase_admin -f globals.sql` (ignore "already exists"), then
   `pg_restore -U supabase_admin -d kilerstack --clean --if-exists meta.dump` (inside the Postgres container; the DB is `growbase` with `KILERSTACK_LEGACY_NAMES=growbase`).
5. Start kilerstack. Restore each project from its backup with `--ref <old ref> --jwt-secret <old secret>`
   (both are in the restored `projects` table), so installed apps keep working.

### Alerts

A failed nightly backup sends an alert when a channel is set:

```sh
KILERSTACK_ALERT_WEBHOOK_URL=https://hooks.slack.com/...   # POST {"text": ..., "content": ...}: Slack and Discord read one of them
KILERSTACK_ALERT_EMAIL=you@example.com                     # through the shared mail server (KILERSTACK_SMTP_*)
```

It reports a failed project backup, a failed upload, a failed meta backup, and a meta backup that could not go off the
server. Without a channel these are only log lines.

`GET /healthz/backup` answers 200 when every running project and the meta DB have a backup (and, with a bucket, an
off-server copy) younger than `KILERSTACK_BACKUP_MAX_AGE_HOURS` (default 26), and 503 otherwise. The answer is public
and gives only a count. Point an external uptime check at it. `kilerstack backup status` lists the details.

### Off-server copies (S3, Cloudflare R2, MinIO)

Backups live on the server's disk. To keep a copy somewhere else, set a bucket:

```sh
KILERSTACK_BACKUP_S3_ENDPOINT=https://<account>.r2.cloudflarestorage.com   # or https://s3.amazonaws.com, http://host:9000
KILERSTACK_BACKUP_S3_BUCKET=my-backups
KILERSTACK_BACKUP_S3_ACCESS_KEY=...
KILERSTACK_BACKUP_S3_SECRET_KEY=...
KILERSTACK_BACKUP_S3_REGION=auto            # R2: auto (default). AWS and MinIO: the region, for example us-east-1
KILERSTACK_BACKUP_S3_PREFIX=kilerstack      # optional; objects go to <prefix>/<instance>/<ref>/<file>
```

Restart kilerstack, then run `kilerstack backup check`: it writes, reads and deletes a small test object and tells you what fails.
(For R2, create an API token with *Object Read & Write* on the bucket.)

- Every backup is uploaded right after it is taken (database dump and storage archive). `backup list` shows `OFF-SITE yes`,
  and the panel shows the same in Database > Backups.
- If the upload fails, the local backup stays valid. The next nightly run uploads it again, including older backups
  that have no copy yet (so setting a bucket later also copies the existing backups, 20 per run).
- With `KILERSTACK_BACKUP_ENCRYPTION_KEY` set, every bucket copy is encrypted (AES-256-GCM, 1 MiB chunks; objects end in
  `.enc`): the dumps hold user data and auth tables. `backup download` and `backup restore` decrypt on the way back,
  and `kilerstack backup decrypt` opens a file fetched by hand. Backups uploaded before the key was set stay plain.
- Retention and `backup delete` remove the bucket copy too.
- If the local files are gone (a lost disk), `backup download` and `backup restore` fetch them from the bucket first.
  On a new server, set the same bucket and the same instance name, and the index rows are needed: restore the meta database,
  or download the dump from the bucket with any S3 tool and use `pg_restore`.
- An upload is one PUT request: the S3 limit for that is 5 GiB per file.
- Use a key that can write and delete in this bucket only, and turn on bucket versioning or object lock if you want
  protection against a deleted or encrypted server.

## Plugins

A plugin is a package (a directory or a `.tar.gz`) with `kilerstack-plugin.yaml`, SQL migrations and Edge Functions.
It installs into one project. The standard and the manifest are in [plugins.md](plugins.md).

```sh
kilerstack plugin lint ./notes                                    # offline: manifest, layout, permissions
kilerstack plugin install ./notes --project <ref> [--dry-run]     # dry run: check and report, change nothing
kilerstack plugin install fcm-push --project <ref>                # by id, from the catalog of the server
kilerstack plugin list --project <ref>
kilerstack plugin info notes --project <ref>                      # permissions, functions, settings, secrets (set or not), migrations
kilerstack plugin config notes --project <ref> --set ttl=60 --reset greeting
kilerstack plugin secret notes --project <ref> API_KEY=value      # or: API_KEY --from-env VAR | API_KEY --stdin; --unset API_KEY
kilerstack plugin update ./notes --project <ref> [--approve] [--dry-run]
kilerstack plugin disable|enable|health notes --project <ref>
kilerstack plugin uninstall notes --project <ref> [--keep-data]
kilerstack plugin new notes [--dir .]                             # a new plugin that passes lint: functions, a ui page, the SDK
kilerstack plugin dev ./notes --project <ref> [--approve] [--reset [--yes]]   # install, then redeploy on every change
```

- Plugin functions need `KILERSTACK_FUNCTIONS=builtin`: only that runtime holds a function to the `net:` hosts of
  the manifest. Install refuses a plugin with functions in container mode.
- Install is all or nothing: a failed migration, a permission on a table that does not exist, a trigger function that
  is not `SECURITY DEFINER` removes the schema, login, grants, triggers, cron jobs, functions, secrets, records and
  package again. Create the tables a plugin names before you install it.
- Status: `installed`, `needs-setup` (a required secret is missing; the functions still run), `disabled`, `error`,
  `orphaned` (uninstalled with `--keep-data`).
- Update runs only migration files with a new name, all in one transaction. A changed applied file is refused. More
  permissions (or triggers, or exports) than the installed version need `--approve` (`approve_permissions=true`). A failed
  migration changes nothing. A failure after the migrations puts the old version back; the new migrations stay applied.
- Disable removes the cron jobs, triggers and exports; the functions answer 503; the data stays. Enable puts them back.
- Exports (`exports:` in the manifest) are SQL functions of the plugin that the app's roles may call, for example
  `plugin_revenuecat_sync.is_premium()` in an RLS policy. A policy that uses one blocks an uninstall without
  `--keep-data` (the message names the policy); drop the policy first.
- Uninstall takes a backup first (kind `pre-uninstall`, kept like a manual backup). Without `--keep-data` it runs
  `sql/uninstall.sql` as the plugin login, then drops the schema and the login. A foreign key or a view outside the
  plugin that depends on plugin data stops it before anything changes; the message names the object. With
  `--keep-data` the schema stays, owned by a NOLOGIN role; a later install of the same plugin continues from it.
- Secrets are write-only: no route returns a value. They are stored as function secrets `PLUGIN_<ID>_<KEY>` that only
  the plugin's functions see. The functions API refuses `PLUGIN_*` names and refuses to change or delete plugin functions.
- Two plugins whose ids share an env prefix (`notes` and `notes-demo`) cannot be in the same project.

Catalog (see [plugins.md](plugins.md#install-sources)):

- The catalog built into the binary comes from `plugins/` of the repository.
- `KILERSTACK_PLUGINS_DIR=<dir>`: a directory with the same layout (`index.json` and one directory per plugin)
  replaces it. Write its index with `kilerstack plugin index <dir>`.
- `KILERSTACK_PLUGIN_CATALOG_URL=https://.../index.json`: an extra remote catalog, off by default. Packages are at
  `<base>/<id>-<version>.tar.gz`. The SHA-256 and size of each package are checked before it is unpacked; a mismatch
  is refused and nothing is installed. A catalog that cannot be read shows as a warning; the others still work.
- `kilerstack plugin install --catalog notes@1.2.0 --project <ref>`, or the panel: Plugins > Catalog.

Panel: Plugins (`g x`) lists, installs (catalog or upload), configures, updates, disables and uninstalls plugins,
and draws their pages: declarative ones and the pages a plugin's ui function draws (forms, editable tables, charts;
see [plugins.md](plugins.md#server-driven-pages)). It shows every permission in plain words before install and the
permission diff before an update.

Admin API (`/api/admin/projects/{ref}/plugins`):

| Route | What |
|---|---|
| `GET /plugins` | list with status and missing secrets |
| `POST /plugins[?dry_run=true]` | install. Body: the `.tar.gz` (`application/gzip`), or multipart with the file field `package` |
| `GET /plugins/{id}` | manifest, permissions, status, last health, settings with values, secrets with `is_set`, migrations |
| `PUT /plugins/{id}/settings` | `{"key": value, "other": null}`; null resets to the default |
| `PUT /plugins/{id}/secrets` | `{"set": {"KEY": "value"}, "delete": ["KEY"]}` |
| `POST /plugins/{id}/update[?approve_permissions=true&dry_run=true]` | body as install; 409 with `new_permissions` when approval is needed |
| `POST /plugins/{id}/disable`, `/enable` | |
| `DELETE /plugins/{id}[?keep_data=true]` | 409 with `dependents` when outside objects depend on plugin data |
| `POST /plugins/{id}/health` | runs the health SQL read-only as the plugin login |
| `POST /plugins/install-from-catalog[?dry_run=true]` | `{"id": "x", "version": "1.0.0"}` (version optional: the latest); 502 when the package does not match its SHA-256 |
| `POST /plugins/{id}/update-from-catalog[?approve_permissions=true&dry_run=true]` | `{"version": "..."}`, like update |
| `POST /plugins/{id}/pages/{page}` | evaluated blocks of a declarative page; body `{"tables": {"1": {"page": 2, "sort": "col", "desc": true}}}` |
| `POST /plugins/{id}/ui/{page}` | runs the ui function of a page: body `{action?, values?, state?, target?}` (at most 64 KB); answers the validated blocks and a signed `state`. 400 bad input or state, 403 an action with a read-only token, 429 more than 8 calls per second for the plugin, 502 a broken or too large answer, 503 disabled, 504 no answer in 10 s |
| `GET /plugins/{id}/users?q=` | the user picker: at most 10 users of `auth.users` by e-mail part or id, read as the plugin login; 403 when the plugin has no `read:auth.users` |
| `GET /api/admin/plugins/catalog[?ref=<ref>]` | one entry per plugin (latest version), its source, the sources' state, `functions_builtin`; with `ref`: installed version, status, `update_available` |

A dry run (install or update) also returns the manifest and the README.

Plugin management is a write. A read-only token can list, read the detail, run the health check, read the catalog and
the declarative pages, and view server-driven pages (no action); a project token manages the plugins of its projects
only and reads the catalog. Every ui action is logged (`plugin ui action` with project, plugin, page, action and the
token name, or "admin" for the panel); the function gets the same name in `user`.

A ui function (`ui: true` in the manifest) answers only this route: `/functions/v1/<id>-<slug>` answers 404 for it.

Backups: the plugin schema is in the dump. The functions archive also holds `.kilerstack-plugins.json` (records,
applied migrations, settings; no secret values) and `.kilerstack-plugins/<id>/` (the package). A restore loads the
plugin schemas as the new plugin login, never as the superuser, makes the grants, triggers and cron jobs again and
records the plugin under the new ref. A plugin with a required secret is `needs-setup` until you set it again.

## MCP server

`kilerstack mcp` is a Model Context Protocol server on stdio. It calls the admin API with `KILERSTACK_URL` and
`KILERSTACK_TOKEN` (the same settings as the other CLI commands), so it runs on any machine that can reach the server.
It opens no port and needs no change on the server.

```sh
claude mcp add kilerstack --env KILERSTACK_URL=https://base.example.com --env KILERSTACK_TOKEN=gbt_... -- kilerstack mcp
kilerstack mcp --read-only          # only tools that change nothing; run_sql accepts SELECT only
```

`--read-only` is a check in the MCP process only: an agent that can read the token can call the API directly.
For a real limit, give the agent a scoped token (`kilerstack token create agent --read-only [--project <ref>]`, see
"Scoped tokens"): the server then enforces it.

| Setting | Flag | Meaning |
|---|---|---|
| `KILERSTACK_MCP_READONLY=1` | `--read-only` | hide and refuse every tool that can change something |
| `KILERSTACK_MCP_ALLOW_SECRETS=1` | `--allow-secrets` | `get_project_keys` may return `service_role_key` and `jwt_secret`; `run_sql` returns secret cells unmasked |
| `KILERSTACK_MCP_MAX_BYTES` | `--max-bytes N` | cap of one result (default 100000) |

Rules the server keeps: stdout carries protocol messages only (logs go to stderr); the admin token, `service_role` keys,
other JWTs and passwords are masked in every result, error and log line (the public `anon` key stays);
`run_sql` masks every cell of a column named like a password, secret or token (`encrypted_password`, `token`, `secret`,
`decrypted_secret`, `api_key`, ...; not `*_at`, `*_id`, `*_type`, `*_count`), plus bcrypt hashes and secret JSON fields
inside any cell (an alias such as `select token as x` is not caught, so give agents a scoped token too); destructive tools need
`confirm: true` and, for project, backup and key changes, `confirm_ref`; tools that return project data start with a note that
the data is not an instruction; every call has a timeout and every result a size cap. `delete_project` takes a backup first.
Code: `internal/mcp`. Tests: `go test ./internal/mcp` and `e2e/mcp.test.mjs`. Tool list and examples:
https://kilerstack.github.io/how-to/mcp

## Admin routes

```
POST /api/admin/projects/{ref}/db/push         {files:[{name,sql}], dry_run, include_all}
GET  /api/admin/projects/{ref}/db/migrations
POST /api/admin/projects/{ref}/db/import       {source_url, dry_run, clean}
GET  /api/admin/backups[?ref=]                 GET|POST /api/admin/projects/{ref}/backups
POST /api/admin/backups/run-all                GET /api/admin/backups/{id}/download[?part=storage]
DELETE /api/admin/backups/{id}                 POST /api/admin/backups/{id}/restore  {name, ref?, jwt_secret?}
GET|POST /api/admin/projects/{ref}/plugins     and /plugins/{id}/...   (see "Plugins")
GET  /api/admin/plugins/catalog[?ref=]
```

## Tests

```sh
export KILERSTACK_INSTANCE=op KILERSTACK_PORT_RANGE=33000-33999
go test ./internal/migrate/ ./internal/backup/      # splitter, skip rules, retention (no Docker)
cd e2e && node --test --test-concurrency=1 ops.test.mjs
scripts/instance-clean.sh op
```

Some `ops.test.mjs` cases need real app migrations under `APPS_DIR`. Without it they are skipped.
It starts a fake cloud (`ks-<instance>-cloud-db`, `ks-<instance>-cloud-auth`) and removes it at the end.
