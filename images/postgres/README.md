# kilerstack Postgres image

`ghcr.io/kilerstack/postgres` is the official Postgres 17 image (Debian, `postgres:17.12-trixie`) plus the extensions
that Supabase projects use and the roles and schemas that kilerstack needs. It is the second Postgres image that
kilerstack can run. The first one, `ghcr.io/supabase/postgres`, stays the default.

## Switch

```sh
export KILERSTACK_POSTGRES_IMAGE=ghcr.io/kilerstack/postgres:17.12-ks1
./bin/kilerstack project create myapp
```

- The setting is `KILERSTACK_POSTGRES_IMAGE`. Default: the pinned Supabase image in `internal/config`.
- It applies **when an instance is created**. The data directory of a cluster keeps the layout of the image that made it.
  Do not point an existing instance at the other image: roles, extension versions and the locale differ.
  To move a project, take a backup (`docs/ops.md`) and restore it into a new instance.
- With the setting off, nothing changes. Bootstrap runs no extra step for the default image.

## What is in it

| Part | Where |
|---|---|
| Postgres 17.12, Debian trixie, ICU locale `en_US.UTF-8` (as the Supabase image) | `Dockerfile` |
| Server settings (`wal_level=logical`, SCRAM, preload libraries) | `postgresql.conf`, `pg_hba.conf` |
| Roles, schemas, grants, event triggers (the init of the Supabase image) | `internal/bootstrap/sql/image_base.sql` |
| Init script that runs that file once | `init/10-kilerstack-base.sh` |
| `pgjwt` (SQL only) | `ext/pgjwt` |
| `pg-safeupdate` and `pg_graphql` (built or downloaded with a pinned hash) | `Dockerfile` |

The container starts `postgres -D /etc/postgresql`, the same command as the Supabase image, so kilerstack starts both
the same way.

### Base layer (roles and schemas)

`internal/bootstrap/sql/image_base.sql` is the single source. It holds what the Supabase image creates at init and
what kilerstack relies on:

- Roles: `supabase_admin` (superuser), `postgres` (demoted: `createdb createrole replication bypassrls`),
  `anon`, `authenticated`, `service_role`, `authenticator`, `supabase_auth_admin`, `supabase_storage_admin`,
  `supabase_realtime_admin`, `dashboard_user`, `supabase_read_only_user`, `supabase_replication_admin`,
  `supabase_etl_admin`, `supabase_privileged_role`; memberships, statement timeouts, `search_path` per role.
- Schemas `extensions`, `auth` (the first GoTrue tables and the `auth.uid()`, `auth.role()`, `auth.email()` helpers),
  `storage`, `realtime`, `graphql`, `graphql_public`; default privileges; the `supabase_realtime` publication.
- Extensions `pgcrypto`, `uuid-ossp` and `pg_stat_statements` in schema `extensions`.
- Event triggers that tell PostgREST to reload its schema cache (`pgrst_ddl_watch`, `pgrst_drop_watch`) and the
  `pg_graphql` access triggers.
- `authenticator` loads `safeupdate` per session: PostgREST refuses `UPDATE` and `DELETE` without `WHERE`, as on Supabase cloud.

Two ways it runs, both with the same file:

1. The image init (`init/10-kilerstack-base.sh`) runs it once, when the data directory is empty, and sets the login role
   passwords to `POSTGRES_PASSWORD`.
2. Bootstrap (`internal/bootstrap`, `ensureBaseLayer`) runs it when the instance uses a non-default image and the roles
   are missing. For the kilerstack image the init has done the work and bootstrap finds the roles. A plain Postgres image
   that has the extensions (and `/etc/postgresql`) works through this path.

The SQL is idempotent. `internal/bootstrap/base_test.go` checks the rules, `scripts/postgres-image-smoke.sh` runs it twice.

Left out on purpose: `supautils` (the `postgres` role gets no extension superpowers; kilerstack runs a statement as
`supabase_admin` when `postgres` lacks the privilege), `pgsodium` and `supabase_vault`, `pgbouncer`, and the `pg_cron`
and `pg_net` event triggers (kilerstack provides its own cron and net schemas).

## Extensions

*added* = in the image. *shimmed* = kilerstack provides the same API without the extension. *missing* = not available.
Versions are the ones in the image built on 2026-12-09; the Supabase image (17.12.0.006) has the versions in the last column where they differ.

| Extension | Status | Source and reason |
|---|---|---|
| plpgsql, pg_stat_statements, pgcrypto, uuid-ossp, pg_trgm | added | Postgres contrib. The first three are created in schema `extensions` by the base layer. |
| hstore, ltree, citext, btree_gin, btree_gist, cube, earthdistance, fuzzystrmatch, intarray, isn, seg, tablefunc, tcn, tsm_system_rows, tsm_system_time, unaccent, dict_int, dict_xsyn, bloom, autoinc, insert_username, moddatetime, refint, sslinfo, dblink, postgres_fdw, pg_buffercache, pg_prewarm, pgstattuple, pgrowlocks, amcheck, pg_walinspect, pageinspect, pg_freespacemap, pg_surgery, pg_visibility, lo, file_fdw | added | Postgres contrib (the same set as Supabase). |
| vector (pgvector 0.8.7) | added | PGDG apt. Supabase: 0.8.2. The e2e suite uses it. |
| postgis, postgis_raster, postgis_topology, postgis_sfcgal (3.7.0) | added | PGDG apt. Supabase: 3.3.7. Biggest part of the image size. |
| pgrouting (4.0.3) | added | PGDG apt. Supabase: 3.4.1. |
| pg_graphql (1.6.3) | added | Release `.deb` of supabase/pg_graphql (Apache-2.0), sha256 pinned in the Dockerfile. Off until `create extension pg_graphql`, as on Supabase. |
| pgjwt (0.2.0) | added | SQL only, vendored from michelp/pgjwt (MIT). |
| pgaudit (17.2), plpgsql_check (2.12), hypopg (1.4.6), rum (1.3), pgtap (1.3.4), pg_partman (5.5.1), pg_repack (1.5.3), http (1.7) | added | PGDG apt. |
| wal2json | added | PGDG apt. An output plugin: no `create extension`. Realtime uses `pgoutput`. |
| pg-safeupdate (1.7) | added | Built in the Dockerfile from source (ISC). Not an extension: a library the `authenticator` role loads. |
| pg_cron | shimmed | The cron schema, `cron.schedule()` and friends, and the job runner are in `internal/cron`. `pg_cron` runs only in one database, and kilerstack needs one scheduler for many project databases. |
| pg_net | shimmed | The `net` schema and `net.http_*` are in `internal/pgnet`; the requests are sent by kilerstack. The extension is not in apt. |
| address_standardizer, address_standardizer_data_us, postgis_tiger_geocoder | missing | Not in the Debian PostGIS package. Rare. |
| pgsodium, supabase_vault | missing | Not in apt; `pgsodium` needs libsodium and a key script, `supabase_vault` depends on its own build. kilerstack keeps function secrets in its own store (panel: Vault). |
| wrappers (Supabase Wrappers) | missing | Rust (pgrx) build. Foreign data wrappers `postgres_fdw`, `dblink` and `http` cover the common cases. |
| pg_jsonschema | missing | Rust (pgrx) build. |
| pg_tle, pg_hashids, pgmq, index_advisor, pg_stat_monitor | missing | Not in apt. Each is a small source build; add one when a project asks for it. |
| pgroonga, pgroonga_database | missing | Needs the Groonga apt repository and a large dependency tree. |
| supautils | missing | Supabase-only server hook. See "Left out on purpose" above. |

`pg_available_extensions` in a project shows exactly what the image has. The panel (Database > Extensions) lists it.

## Differences you may notice

- Collation is ICU `en_US.UTF-8` like Supabase. The libc locale name prints as `en_US.utf8`.
- `postgres` cannot `create extension` for an extension that is not trusted (PostGIS, pgvector). A migration that does
  this through `kilerstack db push` or the SQL editor runs that statement as `supabase_admin` (the existing elevation rule).
- JIT is on (`llvmjit` is in the image), as on Supabase.
- Size and memory, measured on 2026-12-09 (arm64, one project, 150 s idle, PostgreSQL `shared_buffers=256MB`):

  | | kilerstack image | Supabase image 17.12.0.006 |
  |---|---|---|
  | Image size on disk | 793 MB | 1,193 MB |
  | Compressed (`docker save` + gzip) | 278 MB | 364 MB |
  | Container memory, `docker stats` | 85 MiB | 119 MiB |
  | cgroup `anon` memory | 16.6 MB | 20.0 MB |

  The Supabase image preloads `pg_cron`, `pg_net`, `pgsodium`, `supabase_vault`, `pg_tle`, `plan_filter` and
  `supautils`. kilerstack does not need them, and this image loads three libraries.

## Build and test

```sh
docker build -f images/postgres/Dockerfile -t ks-dev-postgres:dev .      # context: repository root
scripts/postgres-image-smoke.sh ks-dev-postgres:dev ks-<instance>-smoke   # roles, schemas, extensions, base layer twice
KILERSTACK_IT=1 KILERSTACK_POSTGRES_IMAGE=ks-dev-postgres:dev go test ./internal/bootstrap/   # fallback path
cd e2e && KILERSTACK_POSTGRES_IMAGE=ks-dev-postgres:dev npm test         # full suite on a fresh instance
```

CI (`.github/workflows/postgres-image.yml`) builds `linux/amd64` and `linux/arm64`, runs the smoke test, and on `main`
pushes `ghcr.io/kilerstack/postgres:<version>`, `:17` and `:sha-<commit>`. The version is in `images/postgres/VERSION`
(`<postgres version>-ks<n>`). Raise `n` when the image changes.

## Licences

The image redistributes Postgres, PGDG packages and the programs above, each under its own licence. Licence files
are in `/usr/share/doc/<package>` in the image. `NOTICE` and `third_party/README.md` list the sources that this
repository copies or adapts.
