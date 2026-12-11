# feedback

In-app feedback and bug reports. The app sends a report (category, message, app version, device, an optional contact
and an optional screenshot path), signed in or not. The team reads and triages the reports on the panel page
**Feedback** and downloads them as CSV.

## Install

```sh
kilerstack plugin install feedback --project <ref>
```

## Permissions and why

| Permission | Why |
|---|---|
| `read:auth.users(id,email)` | The panel shows the e-mail of a signed-in reporter, and the CSV has it, so the team can answer. Nothing else of the user is read. |

No `net:`, no cron, no storage access.

### Screenshots: a path, not an upload

kilerstack plugins have no storage permission in version 1 of the standard, so this plugin cannot receive or read
files. The app uploads the screenshot to Storage itself (to a bucket and with policies you choose) and sends the path
in `screenshot_path`, for example `feedback/2026/12/<uuid>.png`. The plugin checks only that the text looks like a
path (`<bucket>/<object>`, no `..`) and stores it. The panel shows the path as text; open the file in the panel's
Storage page.

## Settings

| Key | Default | What it does |
|---|---|---|
| `categories` | `bug,idea,question,other` | The categories the app may send (comma separated). |
| `max_message` | `4000` | Longest message, in characters (at most 20000). |
| `max_body_kb` | `16` | Largest request body; a larger one answers 413. |
| `per_user_per_hour` | `10` | Reports per signed-in user in the last hour; more answer 429. |
| `per_ip_per_hour` | `30` | Reports per client address in the last hour, signed in or not; more answer 429. |

## Client API

### `POST /functions/v1/feedback-submit` (anon key or user JWT)

```json
{ "category": "bug", "message": "The save button does nothing on the profile screen.",
  "app_version": "2.3.1 (412)", "device": "iPhone 15, iOS 18.2", "contact": "ada@example.com",
  "screenshot_path": "feedback/2026/12/3f1c9a.png" }
```

`category` and `message` are required. `app_version` (50), `device` (200), `contact` (254) and `screenshot_path` are
optional. With a user's JWT the report has the user id; with the anon key it is anonymous.

```sh
curl -s https://api.example.com/functions/v1/feedback-submit -H "apikey: $ANON_KEY" -H "Authorization: Bearer $ANON_KEY" \
  -H 'content-type: application/json' -d '{"category":"idea","message":"Dark mode, please"}'
# {"id": 17}
```

```ts
await supabase.functions.invoke('feedback-submit', { body: { category: 'bug', message, app_version, device } })
```

Errors: 400 (input, with the field), 405, 413 (body too large), 429 (rate limit), 500.

The rate limit per address uses the last entry of `X-Forwarded-For`: the address the kilerstack gateway saw. Entries a
client adds itself are ignored. Behind your own reverse proxy that is the proxy's address, so all clients share one
limit there; raise `per_ip_per_hour` or rely on the per-user limit. The address itself is never stored: the plugin keeps
a SHA-256 of it with a random salt of the install, only for the count.

## Panel

The page **Feedback** (the ui function `feedback-ui`; `/functions/v1/feedback-ui` answers 404): stats (new, new bugs,
being worked on, last 7 days), tabs by status (open, new, triaged, in progress, done, won't fix, all) with a paged
table, a dialog per report with every field and a triage form (status and a note for the team), bulk changes for the
selected rows, and **Download CSV** of the open tab (at most 10000 rows; cells that start with `=`, `+`, `-` or `@`
get a leading `'` so a spreadsheet does not run them).

## Limits

- No reply to the reporter from the panel: use the contact or the user's e-mail.
- No retention job: delete old reports with SQL or keep them.
- The per-address limit is only as good as the address the gateway sees (see above).
