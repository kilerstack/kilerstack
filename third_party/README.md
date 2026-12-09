# third_party

Source code of other projects that kilerstack includes. Each directory keeps its own `LICENSE` and the
license headers of its files. Changes against upstream are listed in a `KILERSTACK.md` inside the directory.

| Directory | Upstream | Version | License | Used for |
|---|---|---|---|---|
| `auth/` | https://github.com/supabase/auth (GoTrue) | v2.199.0, commit `0725a1d90cd9fbbb2a26f3baf18afd400a436f66` | MIT | built-in auth (`KILERSTACK_AUTH=builtin`), see `docs/auth-builtin.md` |
| `auth/internal/forks/envconfig/` | https://github.com/kelseyhightower/envconfig | v1.4.0 | MIT | a copy inside `auth/` that reads settings from a function, not from the process environment |

`auth/` is a separate Go module. The root `go.mod` points at it with a `replace` directive.
The `go` line of `auth/go.mod` and of `auth/internal/forks/godotenv/go.mod` was lowered from 1.27.4 to 1.27.1 to match the root module.
