# Third-party code in this repository

Code or SQL that kilerstack copies or adapts from other projects. Each entry has the source, the version,
the licence and the files in this repository. Programs that kilerstack only pulls as container images are
listed in `NOTICE` instead.

## supabase/postgres (init scripts and settings)

- Source: https://github.com/supabase/postgres, tag `17.12.0.006` (image `ghcr.io/supabase/postgres:17.12.0.006`)
- Licence: PostgreSQL License. Copyright (c) 2020, Supabase.
- Used in:
  - `internal/bootstrap/sql/image_base.sql`: roles, schemas, grants, default privileges, event triggers and the first
    `auth` tables, rebuilt from `ansible/files/postgres_init_scripts` (`init-scripts/`, `migrations/`) of that tag;
  - `images/postgres/postgresql.conf`, `images/postgres/pg_hba.conf`: settings shaped after the image's `postgresql.conf`.
- Changes: merged the migrations into their final state, removed what needs `supautils`, `pgsodium`, `supabase_vault`,
  `pgbouncer`, `pg_cron`, `pg_net` and `orioledb`, made every statement idempotent. The end state was compared with
  the Supabase image (roles, grants, default privileges, schemas, event triggers).

The PostgreSQL License text:

```
Copyright (c) 2020, Supabase

Permission to use, copy, modify, and distribute this software and its documentation for any purpose, without fee, and
without a written agreement is hereby granted, provided that the above copyright notice and this paragraph and the
following two paragraphs appear in all copies.

IN NO EVENT SHALL Supabase BE LIABLE TO ANY PARTY FOR DIRECT, INDIRECT, SPECIAL, INCIDENTAL, OR CONSEQUENTIAL DAMAGES,
INCLUDING LOST PROFITS, ARISING OUT OF THE USE OF THIS SOFTWARE AND ITS DOCUMENTATION, EVEN IF Supabase HAS BEEN
ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.

Supabase SPECIFICALLY DISCLAIMS ANY WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED WARRANTIES OF
MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE. THE SOFTWARE PROVIDED HEREUNDER IS ON AN "AS IS" BASIS, AND
Supabase HAS NO OBLIGATIONS TO PROVIDE MAINTENANCE, SUPPORT, UPDATES, ENHANCEMENTS, OR MODIFICATIONS.
```

## michelp/pgjwt

- Source: https://github.com/michelp/pgjwt, commit `f3d82fd30151e754e19ce5d6a06c71c20689ce3d` (extension version 0.2.0)
- Licence: MIT. Copyright (c) 2016 Michel Pelletier.
- Used in: `images/postgres/ext/pgjwt/` (copied unchanged, with its `LICENSE`).

## Programs added to the Postgres image at build time

These are downloaded or installed while the image builds. Their sources are not in this repository.

| Program | Version | Licence | How |
|---|---|---|---|
| pg_graphql | 1.6.3 | Apache-2.0 | release `.deb` from github.com/supabase/pg_graphql, sha256 pinned in `images/postgres/Dockerfile` |
| pg-safeupdate | 1.7 | ISC | source tarball from github.com/eradman/pg-safeupdate, sha256 pinned, built in the Dockerfile |
| pgvector, PostGIS, pgRouting, pgaudit, plpgsql_check, hypopg, RUM, pgTAP, pg_partman, pg_repack, pgsql-http, wal2json | PGDG packages | PostgreSQL / GPL-2.0+ (PostGIS, pgRouting) / others | `apt` from the PGDG repository |

PostGIS and pgRouting are GPL-2.0-or-later. They are separate packages inside the image and are not linked into
kilerstack. Whoever redistributes the image must also offer their sources (Debian and PGDG provide them).

# Third-party code

kilerstack keeps its dependencies small. This file lists code that is taken or adapted from other
projects, or shipped inside a kilerstack-built image. Each entry gives source, version and licence.
Files that carry adapted code keep the licence header of their source.

## Shipped inside images that kilerstack builds

| What | Source | Version | Licence | Where |
|---|---|---|---|---|
| Deno runtime | https://github.com/denoland/deno (image `denoland/deno`) | 2.5.6 (`debian-2.5.6`) | MIT | `images/functions/Dockerfile`, image `ghcr.io/kilerstack/functions` |

The `kilerstack-fnd` supervisor and its Deno worker script (`internal/functions/runner`) are original
kilerstack code under the Apache License 2.0. They contain no code from Supabase Edge Runtime.

## Pulled at run time (not redistributed)

See `NOTICE`: supabase/postgres, supabase/gotrue, postgrest/postgrest, supabase/realtime, supabase/edge-runtime.

# third_party

Source code of other projects that kilerstack includes. Each directory keeps its own `LICENSE` and the
license headers of its files. Changes against upstream are listed in a `KILERSTACK.md` inside the directory.

| Directory | Upstream | Version | License | Used for |
|---|---|---|---|---|
| `auth/` | https://github.com/supabase/auth (GoTrue) | v2.199.0, commit `0725a1d90cd9fbbb2a26f3baf18afd400a436f66` | MIT | built-in auth (`KILERSTACK_AUTH=builtin`), see `docs/auth-builtin.md` |
| `auth/internal/forks/envconfig/` | https://github.com/kelseyhightower/envconfig | v1.4.0 | MIT | a copy inside `auth/` that reads settings from a function, not from the process environment |

`auth/` is a separate Go module. The root `go.mod` points at it with a `replace` directive.
The `go` line of `auth/go.mod` and of `auth/internal/forks/godotenv/go.mod` was lowered from 1.27.4 to 1.27.1 to match the root module.

kilerstack does not vendor large third-party programs. This file lists the code
that was taken or adapted from another project. Each entry keeps its licence
header in the file itself.

| Where | Source | Version | Licence | What and how it changed |
|---|---|---|---|---|
| `internal/realtime/builtin/sql/realtime_schema.sql` | [supabase/realtime](https://github.com/supabase/realtime) | v2.181.0 | Apache License 2.0, Copyright Supabase, Inc. | The `realtime` schema (types, tables, functions `apply_rls`, `list_changes_sync`, `settled_changes`, `authorize`, `send`, `send_binary`, `broadcast_changes`, ...) that Realtime creates in a tenant database. Dumped from a running tenant and made idempotent. The statements are unchanged. |

The wire format that `realtime-js` and `@supabase/phoenix` speak (Phoenix channels, serializer versions
1.0.0 and 2.0.0) is a public protocol. The Go server in `internal/realtime/builtin` implements it from the client
code and from recorded traces of the Elixir server; it contains no Elixir or JavaScript source.
