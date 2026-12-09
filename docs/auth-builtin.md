# Built-in auth

kilerstack can run GoTrue (the auth server of Supabase) inside its own process instead of in one container per project.
This mode is off by default.

| | `container` (default) | `builtin` |
|---|---|---|
| Where GoTrue runs | one Docker container per project | one API per project in the kilerstack process |
| Code | `ghcr.io/supabase/gotrue:v2.199.0` | `third_party/auth` (supabase/auth v2.199.0, MIT) |
| Database | role `supabase_auth_admin` on `p_<ref>`, pool 3 | the same role, the same database, pool 3 |
| Settings | `project_env` scope `auth` (`GOTRUE_*`) | the same keys, the same panel |

Both modes use the same tables in the project database (`auth.users`, `auth.identities`, `auth.sessions`,
`auth.refresh_tokens`, ...). You can move a project from one mode to the other and back. Users, sessions and
refresh tokens stay.

## Switch

Global default for projects that have no mode of their own:

```sh
export KILERSTACK_AUTH=builtin     # or container (default)
```

One project:

```sh
kilerstack project create myapp --auth-mode builtin
kilerstack project auth-mode <ref> builtin|container|default     # default = follow KILERSTACK_AUTH
curl -X PUT $KILERSTACK_URL/api/admin/projects/<ref>/auth-mode -H "Authorization: Bearer $KILERSTACK_TOKEN" \
     -d '{"mode":"builtin"}'
```

A switch of a running project is immediate. kilerstack stores the mode, removes the auth container (or starts it),
checks the new auth service and restores the old mode if the check fails. The gateway keeps a project row for
2 seconds, so requests in that window may still use the old route.

`GET /api/admin/projects/{ref}` shows `auth_mode`. `GET /api/admin/projects/{ref}/auth-env` shows the `GOTRUE_*`
settings that GoTrue runs with (secrets and the database URL are blanked).

## How it works

- `internal/authbuiltin` keeps one instance per project. It builds an instance on first use: it loads the settings
  from `project_env` (the same `GOTRUE_*` values a container gets), applies the GoTrue migrations as
  `supabase_auth_admin`, opens a pool of 3 connections and starts the background worker of GoTrue (templates, indexes).
- The gateway sends `/auth/v1/*` to the instance through the same reverse proxy as for a container. Headers
  (`X-Forwarded-*`, CORS) and paths are therefore the same in both modes. The answer is buffered in memory.
- A change of a setting (panel, `PUT /env/auth`, `SetEnvs`) builds a new instance and swaps it. The old one serves
  running requests for 30 seconds and then stops. If the new settings do not load, the old instance keeps running
  and the change is rolled back, as in container mode. A change made by another process (the CLI) is picked up
  within 2 seconds.
- A stopped or deleted project stops its instance. A project that left builtin mode in another process is
  stopped by a sweep (every minute).
- Settings that point at `host.docker.internal` (SMTP host, template URLs, hooks, OAuth redirect URIs) are rewritten
  to `127.0.0.1`, because the kilerstack process is the host.
- The panel, `kilerstack project list` and the monitor show the auth service as `running` for a builtin project.
  Logs (Logs > Auth, `GET /projects/{ref}/logs?service=auth`) come from a ring buffer of 1000 lines per project.

## Global state in GoTrue

Upstream's `serve` command assumes one project per process. What was changed to run several in one process is in
`third_party/auth/KILERSTACK.md`. In short: configuration comes from a map (not the process environment), each
instance has its own logger, pool, mailer, rate limiter, hooks, OAuth providers and worker. Process-wide state that
is left is listed there. It holds no project data.

## Differences you should know

- Memory: no container per project. Measured on macOS with Docker Desktop (idle project, after one sign-up and one
  sign-in): a GoTrue container uses about 10.7 MiB; a builtin instance adds about 3 MB to the kilerstack process
  (RSS 70.3 MB with 5 container projects, 84.2 MB after 5 builtin projects, 86.5 MB after more requests).
  The kilerstack binary grows from 26 MB to 62 MB (GoTrue and its dependencies).
- Create time: about 2.0 s per project with a container and 1.9 s builtin (warm template; most of it is the database copy
  and PostgREST).
- Isolation: a container limits memory and can crash alone. A builtin instance shares the process: a bug or a
  panic in GoTrue code is caught per request, but a memory leak or a fatal error affects every project.
  GoTrue's panic recovery is on (`recoverer`).
- The database password of `supabase_auth_admin` is in the kilerstack process (it already is: kilerstack holds the
  superuser password). It is no longer in the environment of a container (`docker inspect`).
- Logs of builtin auth are not in `docker logs`; they are in the panel and the admin API.
- Upgrade: the version is the fork in `third_party/auth`. See `third_party/auth/KILERSTACK.md` for how it was taken.

## Tests

`e2e/auth-diff.test.mjs` creates one container project and one builtin project with the same settings and runs the
same flows against both: sign up with mail, sign in, refresh, user update, recovery by mail, magic link and OTP,
OAuth authorize redirect, MFA (TOTP), the admin API and errors. It compares status codes, header names and the
shape of every body and mail (ids, times and tokens are masked). It also switches one project back and forth and
checks that users and refresh tokens survive.

The whole suite passes in both modes: `KILERSTACK_AUTH=container npm test` and `KILERSTACK_AUTH=builtin npm test`.
