# Contributing to kilerstack

Thanks for your interest. kilerstack is young, so small, focused changes are the easiest to review and merge.

## Before you start

- **Bugs:** open an issue with the steps, what you expected and what happened. Add the kilerstack commit and your OS.
- **Features:** open an issue or a discussion first. A short note on the use case saves you work on a change that does not fit.
- **Security problems:** do not open a public issue. See [SECURITY.md](SECURITY.md).

Good places to start: issues labelled `good first issue` and `help wanted`.

## Set up

You need Go (see `go.mod`), Docker and Node 20 or newer (for the e2e tests).

```sh
git clone https://github.com/kilerstack/kilerstack && cd kilerstack
export KILERSTACK_INSTANCE=dev KILERSTACK_PORT_RANGE=8000-8999
go build -o bin/kilerstack ./cmd/kilerstack
./bin/kilerstack serve            # panel and gateway on http://127.0.0.1:8000
```

The developer guide is [docs/dev.md](docs/dev.md): package layout, the instance and port rules, the panel module pattern.

**Instances.** Every Docker resource is named `ks-<instance>-*`. Use your own instance name and port range for tests
(for example `KILERSTACK_INSTANCE=me1 KILERSTACK_PORT_RANGE=40000-40999`) and clean up with `scripts/instance-clean.sh me1`.
Never touch another instance's resources.

## Checks before a pull request

```sh
gofmt -l .                 # prints nothing
go vet ./...
go test ./...
cd e2e && npm install && npm test   # real supabase-js against a real server; needs Docker, takes ~30 min
```

CI runs the first three on every pull request. Run the e2e files that touch your change locally, for example
`node --test panel-sql.test.mjs`. A change in the gateway, auth, storage or SQL editor needs its e2e file to pass.

## Pull requests

- One topic per pull request. Keep refactors apart from behaviour changes.
- Add or update a test for each behaviour change. For supabase-js compatibility, an e2e test is the proof.
- Write the commit message in the imperative ("Add bucket size limit"), with a short body that says why.
- Update the docs when you change a command, a setting or an endpoint.
- No new runtime dependency without a note on why the standard library is not enough. kilerstack keeps a small
  dependency list on purpose (pgx, golang-jwt).
- The panel is `html/template` and htmx with no build step. Keep it that way: no Node build, no CDN.

## Style

- Go: `gofmt`, standard library first, errors wrapped with context, no panics in request paths.
- Text the user reads (panel, CLI, docs): short sentences, active voice, one term for one thing.
- Security: values go in as query parameters, identifiers through `pg.QuoteIdent`, every POST in the panel checks CSRF,
  secrets are never sent back to the browser.

## Licence

By contributing you agree that your work is licensed under the [Apache License 2.0](LICENSE).
