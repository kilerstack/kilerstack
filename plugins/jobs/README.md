# jobs

A retrying job queue in the project database. Your server, SQL of your app and other plugins enqueue jobs. A job runs
in one of two ways:

- **Pull:** a consumer claims due jobs (`claim`), does the work and reports `complete` or `fail`.
- **Push:** the queue has a `target`. A cron worker POSTs each due job to it: a function of this project
  (`/functions/v1/<name>`) or an http(s) URL. A 2xx answer completes the job.

A failed run retries after `backoff_seconds * 2^(attempt-1)` (at most a day). A job out of attempts is **dead** and
stays until you retry it (panel) or the retention removes it. Claims use `FOR UPDATE SKIP LOCKED`: two consumers never
get the same job. A claim is a lease: a job that is neither completed nor failed in time runs again.

## Install

```sh
kilerstack plugin install jobs --project <ref>
kilerstack plugin secret jobs --project <ref> SIGNING_SECRET --from-env JOBS_SIGNING_SECRET   # for push queues
```

## Permissions and why

| Permission | Why |
|---|---|
| `cron` | `worker` (every 10 seconds) calls the function `jobs-worker`, which sends due jobs of push queues. `reap` (every minute) returns jobs whose lease ran out. `retention` (daily, 03:40 UTC) deletes old done, cancelled and dead jobs. |
| exports `enqueue`, `claim`, `complete`, `fail` | The queue API for SQL of your app and for plugins that list `jobs` in `requires`. |

The shipped manifest has no `net:` permission. The worker reaches the functions of this project through
`SUPABASE_URL`, which every plugin function may reach. To push to another host, install a copy of the plugin whose
manifest adds `net:<host>`; a target on a host that is not on the list fails with "Requires net access".

## Settings and secrets

| Key | Kind | Default | What it does |
|---|---|---|---|
| `SIGNING_SECRET` | secret | - | Signs each request of the worker. Without it, push queues wait (the cron run fails with a clear message) and the panel shows a warning. |
| `batch_size` | number (1-100) | `20` | Jobs the worker claims per round; it sends 5 at a time, for up to 90 seconds per run. |
| `retention_days` | number | `7` | Done and cancelled jobs are deleted after this. |
| `dead_retention_days` | number | `30` | Dead jobs are deleted after this. |

A queue has `target` (empty: pull), `max_attempts` (default 5), `backoff_seconds` (30), `timeout_seconds` (30, per
request, at most 60) and `paused`. Set them on the panel page or with `set_queue`. `enqueue` to a new name makes a
pull queue with the defaults.

## API

### SQL (exports)

```sql
select plugin_jobs.enqueue('emails', '{"to": "ada@example.com"}');                      -- id
select plugin_jobs.enqueue('emails', '{"to": "ada@example.com"}', now() + interval '1 hour', 3);
select * from plugin_jobs.claim('emails', 10, 300);    -- up to 10 jobs, leased for 300 s: id, queue, payload, attempts, max_attempts
select plugin_jobs.complete(42);                       -- true, or false when the job is not running any more
select plugin_jobs.fail(42, 'smtp timeout');           -- 'queued' (retries later), 'dead', or null
```

`claim`, `complete` and `fail` refuse a call made in an app request of a user (JWT role `anon` or `authenticated` in
`request.jwt.claims`): only server code works jobs. `enqueue` is open, so a trigger on a user's insert can enqueue.
Like every export, `anon` and `authenticated` may call `enqueue`: do not wrap it in a public function of your own
without a check.

From another plugin: `requires: [{id: jobs, version: ">=1.0.0"}]`, then call the same functions with the plugin's
own database login. kilerstack grants that login the exports of jobs and nothing else.

### `POST /functions/v1/jobs-api` (service_role key)

```sh
curl -s https://api.example.com/functions/v1/jobs-api -H "Authorization: Bearer $SERVICE_ROLE_KEY" \
  -H 'content-type: application/json' -d '{"action":"enqueue","queue":"emails","payload":{"to":"ada@example.com"}}'
# {"id": 1}
curl ... -d '{"action":"set_queue","name":"emails","target":"/functions/v1/send-email","max_attempts":3}'
curl ... -d '{"action":"claim","queue":"reports","limit":5,"lease_seconds":120}'   # {"jobs": [...]}
curl ... -d '{"action":"complete","id":7}'                                          # {"ok": true}
curl ... -d '{"action":"fail","id":8,"error":"upstream 502"}'                       # {"status": "queued"}
```

### What a push target gets

```
POST <target>
content-type: application/json
x-jobs-signature: t=1765432100,v1=<hex HMAC-SHA256 of "1765432100.<body>" with SIGNING_SECRET>
apikey, authorization: Bearer <anon key>     (only for /functions/v1/... of this project)

{"id": 42, "queue": "emails", "payload": {...}, "attempt": 1}
```

Check the signature and the time in the target (store the same secret there), then answer 2xx. Any other status, a
timeout or a network error fails the run and keeps the start of the answer as `last_error`. A target may get a job
twice (a lease that ran out while it still worked): make the work idempotent by `id`.

```ts
const [t, v1] = (req.headers.get('x-jobs-signature') ?? '').split(',').map((p) => p.split('=')[1])
const body = await req.text()
const key = await crypto.subtle.importKey('raw', new TextEncoder().encode(Deno.env.get('JOBS_SIGNING_SECRET')),
  { name: 'HMAC', hash: 'SHA-256' }, false, ['verify'])
const ok = Math.abs(Date.now() / 1000 - Number(t)) < 300 && await crypto.subtle.verify('HMAC', key,
  Uint8Array.from(v1.match(/../g)!.map((h) => parseInt(h, 16))), new TextEncoder().encode(`${t}.${body}`))
```

## Panel

The page **Jobs** (the ui function `jobs-ui`; `/functions/v1/jobs-ui` and `/functions/v1/jobs-worker` answer 404):
stats (queued, retrying, running, dead, done in 24 hours), tabs by status with a paged table, a detail dialog, retry
(a dead or cancelled job gets its attempts again) and cancel per row or for the selected rows, and the queues with
in-place edits (target, attempts, backoff, paused) and a form to add one.

## Limits

- At least once, not exactly once: a target can see a job twice.
- The worker runs every 10 seconds; a job's `run_at` is the earliest time, not an exact one.
- One worker run sends for at most 90 seconds; the rest waits for the next run.
- Payloads are at most 64 KB. Jobs live in one table; this is a queue for app work, not for millions of jobs a minute.
