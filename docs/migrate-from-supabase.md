# Move a project from Supabase cloud to kilerstack

Follow the steps in this order. Each step names the command and the risk.
Time: about 40 s for `project create`, the rest depends on data size.

## 1. Get two values from the cloud project

- The JWT secret (Settings > API > JWT Secret). With it, the cloud keys that the app already carries stay valid, and refresh tokens keep working.
- The database connection string (Settings > Database). Only needed for `db import`.

Keep both out of git and out of chat logs.

## 2. Create the project with the same JWT secret

```sh
export KILERSTACK_URL=https://base.example.com KILERSTACK_TOKEN=gbt_...      # token: kilerstack token create cli
kilerstack project create myapp --jwt-secret "$CLOUD_JWT_SECRET" \
  --site-url https://app.example.com \
  --redirect-url 'myapp://**,https://app.example.com/**'
```

- `--site-url`: where e-mail links send users when the app gives no `redirectTo`.
- `--redirect-url`: every `redirectTo` your app uses. A mobile deep link such as `myapp://callback` must match one entry.
  If it does not, GoTrue falls back to the site URL and says nothing. Change it later in the panel: Auth > Settings > Redirect URLs.
- The command prints a note about SMTP. Read step 5.
- Two projects can share a name. Pass `--ref` when you need a fixed ref.

## 3. Load the schema and the data

```sh
kilerstack db push <ref> ./supabase/migrations              # supabase layout: <version>_<name>.sql
kilerstack db push <ref> base_schema.sql 006_x.sql 007_y.sql  # any other layout: name each file, in order
kilerstack db import <ref> "$CLOUD_DB_URL" --dry-run        # then without --dry-run
```

- `db push` on a directory skips files that are not named `<version>_<name>.sql`. It prints a warning and exits 0.
  Name such files on the command line.
- `create extension pg_cron|pg_net` is skipped. kilerstack gives every project its own `cron` and `net` schemas.
- `ALTER DATABASE postgres SET ...` runs on the project database (it is named `p_<ref>` here, not `postgres`).
- `db import --clean` drops the public objects of the project first. Run it only on a project you can lose.

## 4. Deploy Edge Functions

```sh
kilerstack functions deploy <ref> ./supabase/functions
kilerstack functions deploy <ref> ./edge-functions --no-verify-jwt webhook   # a plain <slug>.ts file also works
```

Each function is `<dir>/<slug>/index.ts`. A single file `<slug>.ts` at the top is deployed as `<slug>/index.ts`.
Set secrets in the panel (Functions > Secrets) or with `PUT /api/admin/projects/<ref>/functions/secrets`.

## 5. SMTP (required for password reset)

Set one shared mail server for the whole installation with `KILERSTACK_SMTP_HOST`, `_PORT`, `_USER`, `_PASS`, `_ADMIN_EMAIL` and
`_SENDER_NAME`: every project without its own SMTP uses it, and a project's own settings (below) win. Without any SMTP, `resetPasswordForEmail` answers 200 and sends nothing. Set host, port, user, password and sender in the panel (Auth > SMTP),
then use "Send test email". The test runs on the kilerstack server, not inside the auth container.
New projects auto-confirm e-mail addresses. Turn that off in Auth > Settings after SMTP works, or create with `--confirm-email`.

## 6. Sign-in providers

Panel: Auth > Providers. Copy the callback URL into the Google, Apple or GitHub console.
For native sign-in (`signInWithIdToken`) list every client ID in "Authorized client IDs".
A "Bad ID token" error has no detail in the response. Open Logs > auth for the cause.

## 7. Exposed schemas

PostgREST exposes `public` only. If the app calls `supabase.schema('admin')`, expose it:

```sh
curl -X PUT "$KILERSTACK_URL/api/admin/projects/<ref>/env/rest" -H "Authorization: Bearer $KILERSTACK_TOKEN" \
  -H 'content-type: application/json' -d '{"set":{"PGRST_DB_SCHEMAS":"public,admin"}}'
```

kilerstack checks that each schema exists. A bad value is refused and the old one stays.
`max_rows` is 1000, like the cloud default (`PGRST_DB_MAX_ROWS` in the same call).

## 8. Check

1. `curl "$URL/auth/v1/health"` and `curl "$URL/rest/v1/" -H "apikey: $ANON"`.
2. Sign up, sign in, reset password (the mail link must open `.../auth/v1/verify`), call each function.
3. Point a dev build of the app at the new URL and key. Only the URL changes when you reused the JWT secret.
4. Keep the cloud project read-only for a while as a backup.

## Known differences

- Sign-in, OTP and mail endpoints are rate limited per IP and project (30 or 10 per minute, anon key only). The count is per IP, not per account.
- Realtime: the first seconds after a cold tenant subscribes can miss rows. Subscribe early, or retry the first read.
- Image transforms (`render/image`) work for JPEG, PNG, GIF and WebP sources, without AVIF or WebP output: the source type is kept (GIF and WebP give PNG). Sources are limited to 25 MiB and 25 megapixels. Resumable uploads (TUS 1.0.0, as `tus-js-client` uses them) work; the S3 protocol answers 501.
- All projects share Postgres roles. Isolation rests on the JWT secret and the gateway. It does not hold against hostile tenants. kilerstack is for your own projects, not for untrusted tenants.
- Realtime and Functions run as one shared container each.
