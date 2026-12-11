# invite-codes

Invite and referral codes. Operators make codes in batches (with a use limit, an expiry, a referrer and metadata);
the app redeems a code for the signed-in user. The use count goes up in the same statement that checks it, so
parallel redeems never pass the limit. Your app's RLS can ask whether a user redeemed a code (an invite-only beta).

## Install

```sh
kilerstack plugin install invite-codes --project <ref>
```

## Permissions and why

| Permission | Why |
|---|---|
| `read:auth.users(id,email)` | The panel: the referrer picker of the create form, and the e-mails of the users who redeemed a code. A referrer id is checked against `auth.users`. |
| `cron` | The job `prune` (daily, 04:10 UTC) deletes failed tries older than a day. |
| export `has_redeemed(uuid)` | For RLS policies and SQL of your app. It answers only true or false. |

## Settings

| Key | Default | What it does |
|---|---|---|
| `one_code_per_user` | `true` | A user may redeem one code in total. Off: a user may redeem many codes, each once. |
| `max_failed_per_hour` | `10` | Failed redeems (unknown, used up, expired, ...) per user per hour. After that `redeem` answers 429 for an hour, even for a good code: this stops guessing. |

## Client API

### `POST /functions/v1/invite-codes-redeem` (user JWT)

```sh
curl -s https://api.example.com/functions/v1/invite-codes-redeem -H "Authorization: Bearer $USER_JWT" \
  -H "apikey: $ANON_KEY" -H 'content-type: application/json' -d '{"code":"beta-7k2m9qxp"}'
# {"ok": true, "code": "BETA-7K2M9QXP", "metadata": {"plan": "pro"}}
```

Codes are not case-sensitive. Failures answer `{"error", "reason"}`:

| Status | reason |
|---|---|
| 404 | `not_found` |
| 409 | `already_redeemed` (this code), `one_per_user` (another code), `own_code` (the user is the referrer) |
| 410 | `disabled`, `expired`, `used_up` |
| 429 | `rate_limited` |

`{"action": "status"}` answers `{"redeemed": [{code, redeemed_at, metadata}]}` for the user.

```ts
const { data, error } = await supabase.functions.invoke('invite-codes-redeem', { body: { code } })
```

### `POST /functions/v1/invite-codes-admin` (service_role key)

```sh
curl -s https://api.example.com/functions/v1/invite-codes-admin -H "Authorization: Bearer $SERVICE_ROLE_KEY" \
  -H 'content-type: application/json' \
  -d '{"action":"create","count":50,"prefix":"BETA","length":8,"max_uses":1,"expires_at":"2027-01-31T00:00:00Z","batch":"beta","metadata":{"plan":"pro"}}'
# {"codes": ["BETA-7K2M9QXP", ...]}
```

Other actions: `{"action": "disable" | "enable", "codes": [...]}`, `{"action": "get", "code"}` (the code and its
redemptions), `{"action": "list", "batch"?, "limit"?, "offset"?}`. A referral code: `"created_by": "<user id>"`
(that user cannot redeem it). Codes use the letters and digits without 0/O and 1/I; `count` 1-1000, `length` 6-20.

### SQL (export)

```sql
create policy "invited users only" on public.posts for insert to authenticated
  with check (plugin_invite_codes.has_redeemed((select auth.uid())));
```

## Panel

The page **Invite codes** (the ui function `invite-codes-ui`; `/functions/v1/invite-codes-ui` answers 404): stats,
a form that creates a batch (and shows the new codes), the codes with a batch filter and paging, disable and enable
per code and for the selected codes, a dialog with a code and who redeemed it, redemptions per day for 30 days, and
**Export CSV** of the filtered codes.

## Limits

- A code, once redeemed, stays redeemed: there is no undo for a user. Disable the code to stop new redeems.
- The failed-try limit is per user. A new account can guess again; combine it with your sign-up limits.
