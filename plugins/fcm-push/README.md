# fcm-push

Push notifications through Firebase Cloud Messaging (HTTP v1 API) for iOS, Android and web. The app registers its
device token for the signed-in user; your server (or an Edge Function of yours) sends to users or to a topic.

## Permissions and why

| Permission | Why |
|---|---|
| `read:auth.users(id,email)` | The panel: the user picker of **Send test** and the e-mails on **Devices** (version 1.1.0). The functions read no other user data. |
| `net:fcm.googleapis.com` | Send messages (`/v1/projects/<project>/messages:send`). |
| `net:oauth2.googleapis.com` | Exchange the service account's signed JWT for an access token. |
| `cron` | The job `prune` runs daily (04:30 UTC): it deletes devices not seen for 60 days, log rows older than 30 days and outbox rows done for 7 days. The job `deliver` (every 10 seconds) calls `fcm-push-deliver`, which sends what `queue_push` queued. |
| export `queue_push(uuid[], text, text, jsonb)` | SQL of the app and other plugins (`requires: [{id: fcm-push}]`) queue a push without the service_role key. It runs with the plugin's rights for any caller and checks every input. |
| trigger on `auth.users` (delete) | When a user is deleted, `plugin_fcm_push.on_user_delete()` deletes the user's devices. kilerstack creates the trigger; the function is `SECURITY DEFINER` and owned by the plugin, so it needs no right on `auth.users`. |

## Settings and secrets

| Key | Kind | Default | What it does |
|---|---|---|---|
| `FIREBASE_SERVICE_ACCOUNT` | secret (JSON), required | - | Firebase console > Project settings > Service accounts > **Generate new private key**. Paste the whole file. The plugin needs `project_id`, `client_email` and `private_key`; `send` says which field is missing. |
| `default_ttl` | number (0-2419200) | `3600` | Seconds FCM keeps a message for an offline device. A send can override it (`ttl`). |
| `android_channel_id` | text | - | Default Android notification channel. A send can override it. |
| `fcm_base_url` | url | `https://fcm.googleapis.com` | FCM API host (tests use a mock). Another host also needs a `net:` permission. |
| `oauth_token_url` | url | `https://oauth2.googleapis.com/token` | Google OAuth token URL. |

## Client API

### `POST /functions/v1/fcm-push-register` (user JWT)

Body `{token, platform: "ios" | "android" | "web", app_version?, locale?}`. Call it after sign-in and whenever the
token changes. A token is unique: when another user signs in on the same device, the token moves to that user.
`{action: "unregister", token}` removes the user's own device (call it at sign-out).

React Native with `@react-native-firebase/messaging`:

```ts
import messaging from '@react-native-firebase/messaging'
import { Platform } from 'react-native'

await messaging().requestPermission()
const token = await messaging().getToken()
await supabase.functions.invoke('fcm-push-register', {
  body: { token, platform: Platform.OS, app_version: '1.4.0', locale: 'en-US' },
})
messaging().onTokenRefresh((t) => supabase.functions.invoke('fcm-push-register', { body: { token: t, platform: Platform.OS } }))

// sign-out
await supabase.functions.invoke('fcm-push-register', { body: { action: 'unregister', token } })
```

Answer: `{"device": {"id", "platform", "app_version", "locale", "created_at", "last_seen_at"}}` (no token).

### `POST /functions/v1/fcm-push-send` (service_role key)

Server side only: the JWT role must be `service_role` (403 otherwise). Never ship that key in an app.

```json
{ "user_ids": ["<uuid>", "..."], "title": "Hello", "body": "You have a new message",
  "data": { "screen": "inbox", "id": "42" }, "ttl": 600, "android_channel_id": "messages" }
```

or `{"topic": "news", "title": "...", "body": "..."}`. Send either `user_ids` or `topic`. `data` values are strings
(FCM's rule). At most 500 devices per call: split larger audiences.

```sh
curl -s https://api.example.com/functions/v1/fcm-push-send -H "Authorization: Bearer $SERVICE_ROLE_KEY" \
  -H 'content-type: application/json' -d '{"user_ids":["..."],"title":"Hi","body":"Test"}'
```

From another Edge Function:

```ts
await fetch(`${Deno.env.get('SUPABASE_URL')}/functions/v1/fcm-push-send`, {
  method: 'POST',
  headers: { authorization: `Bearer ${Deno.env.get('SUPABASE_SERVICE_ROLE_KEY')}`, 'content-type': 'application/json' },
  body: JSON.stringify(body),
})
```

Answer:

```json
{ "sent": 2, "failed": 1, "results": [
  { "user_id": "...", "device_id": 7, "platform": "ios", "status": "sent", "message_id": "projects/p/messages/1" },
  { "user_id": "...", "device_id": 9, "platform": "android", "status": "unregistered", "error": "404 NOT_FOUND ..." } ] }
```

Errors answer `{"error": "..."}` with status 400 (input), 403, 405, 500, 502 (OAuth or FCM unreachable) or 503 (the
service account is missing or broken).

### `plugin_fcm_push.queue_push(user_ids uuid[], title text, body text, data jsonb)` (SQL, since 1.2.0)

Queues one notification to every device of up to 500 users and returns the outbox id. The cron job `deliver` sends
the queue within about 10 seconds (20 notifications per run), with the same code and log as `send`. A failed send is
tried three times; a bad input fails at once. `data` is a JSON object of strings or `null`.

```sql
select plugin_fcm_push.queue_push(array['<user uuid>']::uuid[], 'New message', 'Ada wrote to you', '{"screen": "inbox"}');
```

Call it from SQL of your app (a trigger, a function) or from a plugin that lists fcm-push in `requires`
(notification-inbox does, as optional). Like every export, `anon` and `authenticated` may call it too: do not put it
behind a public API of your own without a check.

## Panel

Besides the Overview page, the ui function `fcm-push-ui` draws two pages (only the panel can call it:
`/functions/v1/fcm-push-ui` answers 404):

- **Send test**: pick a user (search by e-mail), write a title, a body and optional data (a JSON object of strings),
  and send. The same code as `send` runs (`push.ts`); the result shows one row per device (sent, failed or
  unregistered, with FCM's error), and an unregistered device is deleted. A chart shows the sent and failed messages
  of the last 14 days.
- **Devices**: every registered device with its user's e-mail, platform, app version and last seen time. Search by
  e-mail, user id or platform; page through; delete a device (it asks first). The token is never shown.

## How it works

- `plugin_fcm_push.devices (id, user_id, token unique, platform, app_version, locale, created_at, last_seen_at)`.
- `send` signs a JWT with the service account key (RS256, WebCrypto), exchanges it at `oauth_token_url` and caches the
  access token until two minutes before it expires. It sends one HTTP v1 request per device, 10 at a time, with the
  TTL for Android, APNs and web push.
- FCM `UNREGISTERED` / `NOT_FOUND`, and `INVALID_ARGUMENT` that names the registration token, delete the device and
  log `unregistered`. An `INVALID_ARGUMENT` about the payload does not delete devices.
- `plugin_fcm_push.log` has one row per recipient: user id, device id, topic, title, status, error. Never a token.
- The page **Overview** shows devices per platform, sends and failures in 24 hours, and the last 20 log rows.

- `plugin_fcm_push.outbox` holds the queued notifications (`queued`, `sent`, `failed` with the error).

## Limits

- No scheduling, no retries of failed sends, no per-user preferences or quiet hours. Use a job of your own.
- Topic subscription (`subscribeToTopic`) runs in the app SDK; the plugin only sends to a topic.
- The access token cache lives in one function worker; a new worker asks for a new token.
