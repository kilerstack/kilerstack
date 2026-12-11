# audit-log

An append-only audit log. Your app's SQL, other plugins and your server write entries (who, what, which object,
details); a generic trigger can record the row changes of tables you choose. Each entry is chained to the one before
it by a SHA-256 hash, so a changed, removed or inserted row shows up when you verify the chain.

## Install

```sh
kilerstack plugin install audit-log --project <ref>
```

## Permissions and why

| Permission | Why |
|---|---|
| `read:auth.users(id,email)` | The panel and the CSV show the e-mail of the user who acted, and the actor search finds users by e-mail. |
| `cron` | The job `retention` (daily, 03:50 UTC) deletes entries older than `retention_days` and writes that deletion to the chain. |
| exports `write(text, text, jsonb)`, `write(text, text, jsonb, uuid)` | The write API for SQL of your app and for plugins that list `audit-log` in `requires`. |
| `read:<table>` and a trigger, per audited table (you add them) | See [Recording row changes](#recording-row-changes). |

## Settings

| Key | Default | What it does |
|---|---|---|
| `retention_days` | `365` | Entries older than this are deleted daily. |
| `redact_columns` | `password,encrypted_password,token,secret` | Columns the row trigger stores as `"[redacted]"`. |

## API

### SQL (exports)

```sql
select plugin_audit_log.write('order.refund', 'order:42', '{"amount": 1999, "reason": "damaged"}');
select plugin_audit_log.write('user.ban', 'user:' || p_user, '{}', p_admin_id);   -- with an actor id
```

In an app request (PostgREST, `request.jwt.claims` set) the actor is the JWT's user and role; the fourth argument
counts only without a JWT user. Otherwise the actor is the database login (for a plugin: its own login). Like every
export, `anon` and `authenticated` may call `write`: an app user can add entries under their own id, never under
another user's.

From another plugin: `requires: [{id: audit-log}]` (or `optional: true`), then call `plugin_audit_log.write` with the
plugin's login.

### `POST /functions/v1/audit-log-write` (service_role key)

```sh
curl -s https://api.example.com/functions/v1/audit-log-write -H "Authorization: Bearer $SERVICE_ROLE_KEY" \
  -H 'content-type: application/json' \
  -d '{"action":"invoice.sent","target":"invoice:981","details":{"to":"ada@example.com"},"actor_id":"<uuid>","actor":"billing-worker"}'
# {"id": 1043}
```

`action` (1-100 characters) is required; `target` (300), `details` (a JSON object, 32 KB), `actor_id` and `actor` are
optional. Errors: 400, 403, 405, 500.

## Recording row changes

Plugins cannot create triggers; kilerstack creates the ones a manifest lists. To audit `public.orders`, install a copy
of this plugin whose manifest adds the table:

```yaml
permissions:
  - read:auth.users(id,email)
  - cron
  - read:public.orders          # the panel shows the current row of an entry
triggers:
  - { table: public.orders, events: [insert, update, delete], run: plugin_audit_log.capture }
```

```sh
kilerstack plugin update ./audit-log --project <ref> --approve
```

`capture` is `SECURITY DEFINER` and owned by the plugin login (the standard requires it: the trigger fires for every
role that writes the table). It writes `insert`, `update` or `delete` with the target `public.orders:<id>` (the `id`
column when there is one), the new row, the old row, or for an update only the changed columns as `[old, new]`.
Columns of `redact_columns` are stored as `"[redacted]"`. An update that changes nothing is not written.

The trigger itself needs no grant on the table: Postgres hands it the row. The `read:` permission names the table in
the install review and lets the detail dialog show the row as it is now. Without it the dialog says so.

## Panel

The page **Audit log** (the ui function `audit-log-ui`; `/functions/v1/audit-log-ui` answers 404): a search form
(action, actor as user id, e-mail or role, target, a date range), the entries with paging, a detail dialog (every field,
the hashes, and the current row for a trigger entry), entries per day for 30 days, **Verify chain** and **Download
CSV** of the search (at most 10000 rows, with the hash of each row).

## Tamper evidence, and its limits

- Every entry has `prev_hash` (the hash of the entry before it) and `hash` = SHA-256 over `prev_hash` and its fields.
  `plugin_audit_log.verify(n)` (the **Verify chain** button checks the newest 200000) recomputes every hash and finds
  the first entry that was changed, removed or put in between.
- The table is append-only: a trigger refuses `UPDATE`, `DELETE` and `TRUNCATE` (only the retention job deletes).
- This is tamper-**evident**, not tamper-proof. Someone with full database rights (a superuser, or code running as
  the plugin login) can drop the trigger and rewrite the whole chain from a point on, with new hashes that verify.
  To notice that, copy the head hash that **Verify chain** shows to a place outside this database (a ticket, an
  e-mail, another system) now and then; a later chain that does not contain that hash at that id was rewritten.
- The oldest entry checked is trusted as the start. Retention removes old entries and writes an `audit.retention`
  entry with the number of rows, the last deleted id and its hash; the first remaining entry's `prev_hash` must equal
  that hash.
- Writers take turns (an advisory lock) so the chain is a line. That limits the write rate; it is an audit log, not
  an event stream.
