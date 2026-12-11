# account-deletion

In-app account deletion, as the App Store (guideline 5.1.1(v)) and Google Play require. The user asks in the app,
a grace period runs (the user can cancel in it), then the plugin deletes the user from `auth.users`. The app's own
rows go with it through `on delete cascade`. An anonymous audit row stays.

## Permissions and why

| Permission | Why |
|---|---|
| `read:auth.users(id)` | Check that the user exists, and find the row to delete (`delete ... where id = ...` reads `id`). No other column: the plugin cannot read e-mails, phone numbers or password hashes. |
| `write:auth.users` | Delete the user. The standard has no delete-only permission yet, so this also allows insert and update; the plugin only deletes. |
| `cron` | The job `process-due` runs every 10 minutes and deletes the users whose grace period is over. |

## Settings

| Key | Type | Default | What it does |
|---|---|---|---|
| `grace_days` | number 0-90 | `7` | Days between the request and the deletion. `0`: at once (in `auto` mode the request call deletes the user). |
| `mode` | `auto` or `manual` | `auto` | `auto`: delete when the grace period is over. `manual`: also wait for an operator's approval. |
| `anonymize_audit` | boolean | `true` | After the deletion, clear the user id and reason of the request. The audit row has only a SHA-256 of the user id in any case. |

No secrets.

## Prepare your tables

Every table of the app that holds user data must reference `auth.users(id)` with `on delete cascade`, or the deletion
fails (the request becomes `failed` and an operator sees the error):

```sql
create table public.profiles (
  id uuid primary key references auth.users (id) on delete cascade,
  display_name text
);
-- An existing foreign key:
alter table public.orders drop constraint orders_user_id_fkey,
  add constraint orders_user_id_fkey foreign key (user_id) references auth.users (id) on delete cascade;
```

Rows that must stay (invoices, for example) use `on delete set null` instead.

**Storage files are not removed by this version**: the standard has no storage permission yet. Remove a user's files
in your app before the request, or with a job of your own.

## Client API

All functions need the user's JWT (supabase-js sends it). Errors answer `{"error": "..."}` with status 400, 401
(no user JWT), 404, 405 or 500. A request in the answers has `id`, `status` (`requested`, `approved`, `cancelled`,
`completed`, `failed`), `reason`, `requested_at`, `due_at`, `approved_at`, `cancelled_at`, `completed_at`.

```ts
// Ask for deletion (idempotent: a second call returns the open request)
const { data } = await supabase.functions.invoke('account-deletion-request', { body: { reason: 'not using it' } })
// data.request.status: 'requested' (with due_at) or, with grace_days 0, 'completed'
if (data.request.status === 'completed') await supabase.auth.signOut()

// Show the state, for example "Your account will be deleted on <due_at>. Cancel?"
const { data: s } = await supabase.functions.invoke('account-deletion-status', { method: 'GET' })

// Cancel during the grace period (404 when there is nothing to cancel)
await supabase.functions.invoke('account-deletion-cancel', { method: 'POST' })
```

With `fetch`:

```ts
await fetch(`${SUPABASE_URL}/functions/v1/account-deletion-request`, {
  method: 'POST',
  headers: { apikey: SUPABASE_ANON_KEY, authorization: `Bearer ${session.access_token}`, 'content-type': 'application/json' },
  body: JSON.stringify({ reason: '' }),
})
```

After the deletion the user's sessions are gone, but an access token stays valid until it expires (one hour by
default): sign the user out in the app.

### Operator API: `POST /functions/v1/account-deletion-admin` (service_role key)

```sh
URL=https://api.example.com/functions/v1/account-deletion-admin
KEY=<service_role key>
curl -s $URL -H "Authorization: Bearer $KEY" -H 'content-type: application/json' -d '{"action":"list","status":"requested"}'
curl -s $URL -H "Authorization: Bearer $KEY" -H 'content-type: application/json' -d '{"action":"approve","id":12}'
curl -s $URL -H "Authorization: Bearer $KEY" -H 'content-type: application/json' -d '{"action":"reject","id":12,"note":"fraud check"}'
curl -s $URL -H "Authorization: Bearer $KEY" -H 'content-type: application/json' -d '{"action":"delete-now","id":12}'
```

`delete-now` deletes at once, whatever the grace period and mode; it also retries a `failed` request.

## Panel

Besides the Overview page, the page **Requests** comes from the ui function `account-deletion-ui` (only the panel
can call it: `/functions/v1/account-deletion-ui` answers 404). It shows the counts on top, tabs by status (open,
requested, approved, failed, completed, cancelled, all), and a paged table with the actions **Approve**, **Reject**
and **Delete now** (both ask first) and **Details** (a dialog with the whole request). The panel keeps the chosen tab.
A rejection from the panel names the panel user in the note ("rejected by admin in the panel").

## How it works

- `plugin_account_deletion.requests` holds one row per request. A user has at most one open request (`requested`,
  `approved` or `failed`).
- The cron job calls the procedure `process_due()`. It takes the due requests (`auto`: requested or approved;
  `manual`: approved only) and handles each in its own transaction: `delete from auth.users`, an audit row, status
  `completed`. A failure (a foreign key without cascade, for example) marks that request `failed` with the error and
  the next one goes on. A failed request waits for an operator (`delete-now` or `reject`).
- `plugin_account_deletion.audit (user_hash, completed_at, grace_days, mode)` keeps a SHA-256 of the user id and no
  personal data.
- The page **Overview** shows open requests, requests due in 24 hours, completions in 30 days, failures, and the
  latest requests.

## Limits

- Deletion runs at most every 10 minutes after the due time (or at once with `grace_days` 0 in `auto` mode).
- Storage files are not removed (see above). Rows in tables without `on delete cascade` block the deletion.
- `write:auth.users` is wider than this plugin needs (see Permissions).
