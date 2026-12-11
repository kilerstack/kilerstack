# notification-inbox

An in-app inbox per user. The app lists the user's messages and marks them read; operators (the panel), your server
and SQL of your app send messages to one user or a segment. With the setting `also_push`, a send also queues a push
notification through the [fcm-push](../fcm-push/README.md) plugin when that plugin is installed. It works without it.

## Install

```sh
kilerstack plugin install notification-inbox --project <ref>
```

or **Plugins > Catalog** in the panel. Nothing else to set up: no secret.

## Permissions and why

| Permission | Why |
|---|---|
| `read:auth.users(id,email)` | Segments: a send checks the user id, finds every user, or the users of an e-mail domain. The panel's user picker searches by e-mail. |
| `cron` | The job `retention` (daily, 03:20 UTC) deletes read messages older than `retention_days`, and the send log after a year. |
| export `notify(uuid, text, text, jsonb)` | SQL of your app (a trigger, a function) and other plugins put a message in a user's inbox. |
| export `unread_count()` | The caller's unread count (from `request.jwt.claims`), for an RPC function of your app. |
| uses `fcm-push` (optional) | `requires: [{id: fcm-push, optional: true}]`: when it is installed, the plugin may call its export `queue_push`. Nothing else of fcm-push. |

## Settings

| Key | Default | What it does |
|---|---|---|
| `retention_days` | `90` | Read messages older than this are deleted daily. Unread messages stay. |
| `also_push` | `false` | Every send also queues a push (title, body, `data` as strings) through fcm-push 1.2.0 or later. When fcm-push is missing or disabled, the send still works and the log says `skipped`. |

## Client API

### `POST /functions/v1/notification-inbox-api` (user JWT)

| Body | Answer |
|---|---|
| `{"action": "list", "limit"?: 1-100, "before"?: <id>, "unread_only"?: bool}` | `{"items": [{id, title, body, data, created_at, read_at}], "unread", "next_before"}`, newest first. Pass `next_before` as `before` for the next page. |
| `{"action": "read", "ids": [<id>, ...]}` (1-100) | `{"updated": n}` |
| `{"action": "read_all"}` | `{"updated": n}` |
| `{"action": "unread_count"}` | `{"unread": n}` |

```sh
curl -s https://api.example.com/functions/v1/notification-inbox-api -H "Authorization: Bearer $USER_JWT" \
  -H "apikey: $ANON_KEY" -H 'content-type: application/json' -d '{"action":"list","limit":20}'
```

```ts
const { data } = await supabase.functions.invoke('notification-inbox-api', { body: { action: 'list', limit: 20 } })
await supabase.functions.invoke('notification-inbox-api', { body: { action: 'read', ids: [data.items[0].id] } })
```

The function runs each call in a transaction with the caller's claims (`request.jwt.claims`, from the JWT the gateway
verified). The table has row level security, forced for the plugin login too: the policy lets a call see and change
only the rows of `sub`. A user cannot read or mark another user's messages, even with a wrong id. Errors: 400
(input), 401 (no user JWT), 405, 500.

### `POST /functions/v1/notification-inbox-admin` (service_role key)

Server side only (403 otherwise).

```json
{ "action": "send", "segment": { "kind": "user", "user_id": "<uuid>" },
  "title": "Your order shipped", "body": "It arrives Tuesday.", "data": { "screen": "orders", "id": 42 } }
```

Segments: `{"kind": "user", "user_id"}`, `{"kind": "users", "user_ids": [...]}` (at most 10000; unknown ids are
skipped), `{"kind": "all"}`, `{"kind": "email_domain", "domain": "example.com"}`. At most 100000 recipients per send.
Answer: `{"send_id", "recipients", "push": "" | "queued" | "skipped: ..." | "failed: ..."}`.

```sh
curl -s https://api.example.com/functions/v1/notification-inbox-admin -H "Authorization: Bearer $SERVICE_ROLE_KEY" \
  -H 'content-type: application/json' -d '{"action":"send","segment":{"kind":"all"},"title":"Maintenance tonight"}'
```

### SQL (exports)

```sql
-- in a trigger or function of your app
select plugin_notification_inbox.notify(new.user_id, 'New comment', left(new.text, 200), jsonb_build_object('post', new.post_id));

-- an RPC for the app: the caller's unread count
create function public.inbox_unread() returns integer language sql security invoker
  as $$ select plugin_notification_inbox.unread_count() $$;
```

Like every export, `anon` and `authenticated` may call `notify` too. Do not wrap it in a public function of your own
without a check of who may send to whom.

## Panel

The page **Inbox** (the ui function `notification-inbox-ui`; `/functions/v1/notification-inbox-ui` answers 404):
stats (messages, unread, users with unread, sends in 24 hours, the push setting), a send form (one user with the user
picker, every user, or an e-mail domain; title, body, data), a chart of messages per day, and the **Inbox log** of
sends with paging and a detail dialog (recipients, how many still have it, how many read it).

## How it works

- `plugin_notification_inbox.items (id, user_id, title, body, data, send_id, created_at, read_at)` with a row policy
  `is_admin() or user_id = uid()`. `uid()` reads `sub` of `request.jwt.claims`; operator paths (`send_to`, the panel,
  the cron job) set `plugin_notification_inbox.admin` for their transaction.
- `plugin_notification_inbox.sends` is the log: source (`panel`, `admin`, `sql`), who, the segment, the title, the
  number of recipients and the push result.
- `send_to` does the work for every path. With `also_push`, it calls `plugin_fcm_push.queue_push` in batches of 500
  users; an error there (not installed, disabled) is caught and logged, and the messages stay.

## Limits

- The row policy protects against a mistake in the plugin's own code. The plugin login owns the table and can set
  the admin flag; it is not a wall against the plugin itself.
- A segment send inserts all rows in one transaction. 100000 recipients is the limit per send.
- No realtime: the app polls (`unread_count`) or refreshes on a push.
- A push carries the title, the body (cut to 2000 characters) and `data` with values as strings; FCM's reserved keys
  are dropped.
