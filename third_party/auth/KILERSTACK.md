# kilerstack changes to supabase/auth

Upstream: https://github.com/supabase/auth, tag `v2.199.0`, commit `0725a1d90cd9fbbb2a26f3baf18afd400a436f66`.
License: MIT (`LICENSE`, Copyright (c) 2021-2025 Supabase). Upstream history is not kept here. To see the exact
difference, check out the tag and run `diff -r` against this directory.

Why a fork: upstream's `serve` command owns the whole process (one configuration from the process
environment, one database, one logger). kilerstack runs one GoTrue API per project in one process.

## Left out (not needed to run the API)

`.git`, `.github`, `docs`, `hack`, `client`, `tools`, `Dockerfile*`, `docker-compose-dev.yml`, `lefthook.yml`, `app.json`,
`init_postgres.sh`, `example*.env`, `Makefile`, `CHANGELOG.md`, every `*_test.go` file and the `testdata` directories
(upstream tests contain sample tokens that trigger secret scanners; they need a database and are not run here).

## Changed or added

| File | Change |
|---|---|
| `go.mod`, `internal/forks/godotenv/go.mod` | `go 1.27.4` lowered to `go 1.27.1` (same toolchain as kilerstack). |
| `kilerstack/kilerstack.go` | New. The only entry point kilerstack uses: `Check`, `Migrate`, `Start`, `Instance.ServeHTTP/Close`, `SetGlobalLog`. Builds one API from a map of `GOTRUE_*` values. Own logger, own worker, own DB pool per instance. |
| `internal/conf/confmap/confmap.go` | New. Loads `GlobalConfiguration` from a map, not from the process environment. |
| `internal/forks/envconfig/` | New. Copy of kelseyhightower/envconfig v1.4.0 with `ProcessWith(lookup, ...)`. |
| `migrations/embed.go` | New. Embeds the SQL migrations (upstream embeds them in `main.go`). |
| `internal/api/options.go`, `internal/api/api.go` | `WithLogger` option. The request logger was the global logrus logger. |
| `internal/utilities/url_validator.go`, `internal/api/ssoadmin.go` | `NewSSRFProtectedClient`; the SAML metadata fetch (`POST /admin/sso/providers`, only with `GOTRUE_SAML_ENABLED`) now refuses private, loopback and link-local addresses. Upstream uses `http.DefaultClient`. Inside the host process such a request would reach host services. |

## Global state that is left as it is

These are shared by all instances in the process. They hold no project data.

- The default logrus logger: a few log calls of upstream do not carry a project. `SetGlobalLog` keeps warnings and errors, drops the rest.
- `pop` (the migration library): `pop.SetLogger` is set once to a no-op.
- `crypto.PasswordHashCost`: constant per process.
- OpenTelemetry metrics and tracing: never configured by `kilerstack/`, so they stay no-ops.
- `provider` and `sms_provider` read `GOTRUE_INTERNAL_HTTP_TIMEOUT` once from the process environment (default 10 s).
- `sebest/xff` trusts forwarded headers from every peer (upstream default). kilerstack's gateway always sets them.
