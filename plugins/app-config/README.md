# app-config

Remote config for a mobile app in one request: force update, maintenance mode, feature flags with a percent
rollout, and config values. The app calls it at start (and on resume); no app release is needed to change any of it.

## Permissions

None beyond its own schema `plugin_app_config`. The plugin has no network access and reads no table of the project.

## Settings

The **Settings** tab of the plugin is the editor for these.

| Key | Type | Default | What it does |
|---|---|---|---|
| `maintenance_enabled` | boolean | `false` | Maintenance mode on or off. |
| `maintenance_message` | text | "We are doing maintenance..." | Text the app shows during maintenance. |
| `maintenance_until` | text | - | Optional ISO date (`2026-12-24T08:00:00Z`). After it, maintenance is off by itself. |
| `ios_min_version`, `android_min_version` | text | - | An older app version must update (`update.required`). |
| `ios_recommended_version`, `android_recommended_version` | text | - | An older app version is asked to update (`update.recommended`). |
| `ios_store_url`, `android_store_url` | url | - | Where the update button goes. |
| `update_message` | text | "A new version is available." | Text of the update prompt. |

No secrets.

## Client API

### `GET /functions/v1/app-config-get` (no JWT needed)

Query (or a JSON body with `POST`): `platform` (`ios`, `android` or `web`, required), `app_version` (`1.2.3`,
optional), `device_id` (optional, at most 200 characters). Send the user's JWT when the user is signed in: the user
id then buckets the flag rollouts, so a user sees the same flags on every device.

```json
{
  "update": { "required": false, "recommended": true, "store_url": "https://apps.apple.com/app/id123", "message": "A new version is available." },
  "maintenance": { "enabled": false, "message": null, "until": null },
  "flags": { "new_paywall": true, "dark_mode": false },
  "config": { "max_upload_mb": 25, "support_email": "help@example.com" }
}
```

The answer has `Cache-Control: public, max-age=60` and `Vary: Authorization`.

React Native with supabase-js:

```ts
import { Platform } from 'react-native'
import * as Application from 'expo-application'

const { data, error } = await supabase.functions.invoke('app-config-get', {
  body: { platform: Platform.OS, app_version: Application.nativeApplicationVersion, device_id: installId },
})
if (data?.maintenance.enabled) showMaintenance(data.maintenance.message)
else if (data?.update.required) showForceUpdate(data.update.store_url, data.update.message)
const newPaywall = data?.flags.new_paywall ?? false
```

With `fetch` (no supabase-js):

```ts
const r = await fetch(`${SUPABASE_URL}/functions/v1/app-config-get?platform=ios&app_version=1.2.3&device_id=${installId}`,
  { headers: { apikey: SUPABASE_ANON_KEY } })
const cfg = await r.json()
```

Errors answer `{"error": "..."}` with status 400 (bad input) or 500.

Version rules: `1.10.0` is newer than `1.9.2`; `1.2` equals `1.2.0`; a pre-release (`1.2.0-beta.1`) is older than
`1.2.0`; build metadata (`+45`) is ignored. An app that sends no `app_version` never gets an update prompt.

### `POST /functions/v1/app-config-admin` (service_role key)

How CI edits flags and config values. People use the panel pages (see [Panel](#panel)). It refuses any JWT whose
role is not `service_role` (403). Never ship the service_role key in an app.

```sh
URL=https://api.example.com/functions/v1/app-config-admin
KEY=<service_role key>
# Create or change a flag (fields you leave out keep their value)
curl -s $URL -H "Authorization: Bearer $KEY" -H 'content-type: application/json' \
  -d '{"action":"set_flag","name":"new_paywall","enabled":true,"rollout_percent":20,"description":"Paywall v2"}'
# Set a config value (any JSON value)
curl -s $URL -H "Authorization: Bearer $KEY" -H 'content-type: application/json' \
  -d '{"action":"set_config","key":"max_upload_mb","value":25}'
# List, delete
curl -s $URL -H "Authorization: Bearer $KEY" -H 'content-type: application/json' -d '{"action":"list"}'
curl -s $URL -H "Authorization: Bearer $KEY" -H 'content-type: application/json' -d '{"action":"delete_flag","name":"new_paywall"}'
curl -s $URL -H "Authorization: Bearer $KEY" -H 'content-type: application/json' -d '{"action":"delete_config","key":"max_upload_mb"}'
```

Names and keys match `[A-Za-z0-9_.-]{1,64}`. A config value is at most 16 KB of JSON.

## How it works

- Two tables: `plugin_app_config.flags (name, enabled, rollout_percent, description, updated_at)` and
  `plugin_app_config.config (key, value jsonb, description, updated_at)`.
- A flag is on when it is enabled and the caller's bucket is below `rollout_percent`. The bucket is the first 32 bits
  of SHA-256 of `<flag name>:<user id or device_id>`, mod 100: stable per user and flag, and independent between flags.
  A flag with a rollout below 100 is off for a caller with neither a user id nor a `device_id`.
- The page **Overview** shows maintenance, the number of flags, the minimum versions, and both tables.

## Limits

- The user id of the JWT is not verified in `app-config-get` (it is a public function). A caller can pick its
  rollout bucket. Use flags for rollouts, never for access control.
- Settings changes reach the function within seconds; the client may cache an answer for 60 seconds.
- Version 1 has no flag targeting by country, app version or user group.

## Panel

Besides the Overview page, the plugin draws two pages with its ui function `app-config-ui` (only the panel can call
it: `/functions/v1/app-config-ui` answers 404):

- **Flags**: every flag in an editable table. Switch `enabled` and change `rollout_percent` in place; add a flag in a
  dialog (the name and the percent are checked, and the error shows next to the field); delete with a confirmation.
- **Config**: every config value. Add or edit one with its value as JSON (the panel checks that it parses), or
  delete it.

Changes reach apps at their next fetch (the answer is cached for 60 seconds).
