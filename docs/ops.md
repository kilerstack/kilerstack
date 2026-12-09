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

New sub-commands register from `init()` with `cli.Register(cli.Command{...})`. `cmd/kilerstack/main.go` dispatches to them.

## db push

```sh
kilerstack db push <ref> ./supabase/migrations            # Supabase layout: <version>_<name>.sql
kilerstack db push <ref> complete_scheme_new.sql 006_a.sql 007_b.sql   # any layout, order as given
kilerstack db push <ref> ./supabase/migrations --dry-run  # run in one transaction, list every error, roll back
kilerstack db migrations <ref>                            # applied versions
```

- A directory takes only `<digits>_<name>.sql` files, sorted by version. Other `.sql` files are ignored with a warning.
- A file path takes any name. Version and name for `complete_scheme_new.sql` are both `complete_scheme_new`.
- History goes to `supabase_migrations.schema_migrations (version, statements[], name)`, the Supabase CLI format.
- Each file runs in one transaction with its history row. The first failing file stops the push; earlier files stay.
- Statements run as role `postgres` with `search_path = "$user", public, extensions`.
  If a statement fails with SQLSTATE 42501, it runs once more as `supabase_admin`. The result lists such statements.
- `BEGIN`/`COMMIT` lines are dropped (kilerstack wraps the file). `CREATE INDEX CONCURRENTLY` runs without `CONCURRENTLY`.
- `create|drop|alter extension pg_cron|pg_net` is skipped with a warning (see `internal/migrate/skipext.go`).
- After a push that applied files: `NOTIFY pgrst, 'reload schema'`.
- The project DB owner becomes `postgres` on the first push (the core clones it as `supabase_admin`).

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
kilerstack backup download <id> out.dump [--storage]
kilerstack backup restore <id> --name NAME [--ref REF] [--jwt-secret S]    # into a NEW project
kilerstack backup delete <id>
```

- Files: `<data dir>/backups/<ref>/<UTC timestamp>.dump` (`pg_dump -Fc` of the whole project DB) and
  `.storage.tar.gz` (when `<data dir>/storage/<ref>` exists). Index table `backups` in the meta DB.
- `kilerstack serve` runs the nightly backup at 03:00 local time (`KILERSTACK_BACKUP_HOUR`, `KILERSTACK_BACKUP=off` to disable).
- Retention (nightly backups only): newest of each of the last 7 days, newest of each of the last 4 ISO weeks (UTC),
  and always the single newest. Manual backups are never pruned.
- Backups of a deleted project stay and can be restored.
- Restore creates a project, stops it, runs `pg_restore --clean --if-exists` as `supabase_admin`, unpacks the storage archive
  and starts it. Settings in `project_env` (SMTP, OAuth, function secrets) are not part of a backup.
- Background tasks: other packages add a serve-time goroutine with `server.RegisterBackground(name, fn)`.

## Admin routes

```
POST /api/admin/projects/{ref}/db/push         {files:[{name,sql}], dry_run}
GET  /api/admin/projects/{ref}/db/migrations
POST /api/admin/projects/{ref}/db/import       {source_url, dry_run, clean}
GET  /api/admin/backups[?ref=]                 GET|POST /api/admin/projects/{ref}/backups
POST /api/admin/backups/run-all                GET /api/admin/backups/{id}/download[?part=storage]
DELETE /api/admin/backups/{id}                 POST /api/admin/backups/{id}/restore  {name, ref?, jwt_secret?}
```

## Tests

```sh
export KILERSTACK_INSTANCE=op KILERSTACK_PORT_RANGE=33000-33999
go test ./internal/migrate/ ./internal/backup/      # splitter, skip rules, retention (no Docker)
cd e2e && node --test --test-concurrency=1 ops.test.mjs
scripts/instance-clean.sh op
```

`ops.test.mjs` needs the sibling projects (recallly, orbit, sayitup) under `APPS_DIR` (default `/Users/burakhan/www/growly`).
It starts a fake cloud (`ks-<instance>-cloud-db`, `ks-<instance>-cloud-auth`) and removes it at the end.
