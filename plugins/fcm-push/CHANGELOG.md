# Changelog

## 1.2.0

- `plugin_fcm_push.queue_push(user_ids uuid[], title text, body text, data jsonb)`, an export: SQL of the app and
  plugins that list fcm-push in `requires` (notification-inbox) queue a push without the service_role key.
- The cron job `deliver` (every 10 seconds) calls the new function `fcm-push-deliver`, which sends the queue with the
  same code as `send`. Only kilerstack calls it (`/functions/v1/fcm-push-deliver` answers 404).
- Migration `002_outbox.sql`: the table `outbox`; `prune` also deletes outbox rows done for 7 days.
- An update from 1.1.0 needs the approval of the new export.

## 1.1.0

- Panel pages from a ui function (`fcm-push-ui`, reachable only from the panel): **Send test** (a user picker, title,
  body and data, the result per device, a chart of sent and failed messages per day) and **Devices** (search by
  e-mail, user id or platform, paging, delete). Tokens are never shown.
- New permission `read:auth.users(id,email)`, for the user picker and the e-mails on the Devices page. An update
  from 1.0.0 needs the approval of this permission.
- The sending code moved to `functions/send/push.ts`; the ui function has a copy. No change in behavior.

## 1.0.0

- First version: device registration (move a token to the newest user, unregister), sending to users (at most 500
  devices, 10 in parallel) and topics through FCM HTTP v1 with a cached OAuth token (RS256 JWT, WebCrypto), removal
  of unregistered tokens, a send log without tokens, a trigger that removes a deleted user's devices, daily pruning,
  Overview page.
