# email-campaigns

Send offers and news by e-mail to the users of a project who agreed to get them. You write the texts in the panel, get a
test mail, approve, and the plugin sends slowly over SMTP. Every mail has a one-click unsubscribe.

## Install

```sh
kilerstack plugin install email-campaigns --project <ref>
kilerstack plugin secret email-campaigns --project <ref> SMTP_USER --from-env SMTP_USER
kilerstack plugin secret email-campaigns --project <ref> SMTP_PASSWORD --from-env SMTP_PASSWORD
kilerstack plugin config email-campaigns --project <ref> --set from_name=MyApp --set from_email=news@example.com \
  --set "sender_address=Example Ltd, 1 Main St, Dublin" --set public_url=https://<ref>.api.example.com
```

Then open **Campaigns** in the panel and press **Check the mail server**. It signs in and sends nothing.

Use a separate subdomain for the sender, so complaints about offers do not hurt your password mails.

## Consent: what the app does

The app stores the choice in the user's metadata, under the key `marketing_email` (setting `consent_key`):

```ts
await supabase.auth.updateUser({ data: { marketing_email: { granted: true, at: new Date().toISOString(), locale: 'tr' } } })
```

- Only `granted: true` (the JSON boolean) counts. A missing value means no.
- `locale` picks the language of the mail. Without it the user gets the default language of the campaign.
- An unsubscribe sets `granted: false`, `at` and `source: "email"` in the same place, so the switch in the app shows it
  after its next session refresh.

## Permissions and why

| Permission | Why |
|---|---|
| `read:auth.users(...)` | Finds who agreed and their address. Leaves out unconfirmed, guest, banned and deleted users. |
| `write:auth.users(raw_user_meta_data)` | The unsubscribe link writes the refusal where the app reads it. Only this column. |
| `net:smtp-relay.brevo.com` | The mail server. For another one install a copy of the plugin whose manifest names it. |
| `cron` | `deliver` runs every minute. |
| trigger on `auth.users` (delete) | A deleted user leaves the queue, and the log forgets the user id. |
| `requires: revenuecat-sync` (optional) | Leaves out subscribers through `is_premium`. |

## Settings and secrets

| Key | Kind | Default | What it does |
|---|---|---|---|
| `SMTP_USER`, `SMTP_PASSWORD` | secret, required | - | The SMTP login (for Brevo: SMTP & API > SMTP). |
| `from_name`, `from_email`, `reply_to` | text | - | The sender. The domain needs DKIM at the provider. |
| `sender_address` | text | - | Fills `{{sender_address}}` in the footer. |
| `public_url` | url | - | Start of the unsubscribe links. |
| `test_address` | text | - | Default for test mails. |
| `consent_key` | text | `marketing_email` | See above. |
| `per_minute` | number | `30` | Mails per run. |
| `per_day` | number | `200` | Mails per rolling 24 hours, over all campaigns. Test mails do not count. |
| `smtp_host`, `smtp_port` | | `smtp-relay.brevo.com`, `2525` | |
| `smtp_security` | select | `starttls` | `tls` for port 465. `none` is for a local test server and never sends the password. |

## A campaign

1. **New campaign**: a name, the default language, and whether to leave out subscribers.
2. **Texts**: subject and HTML per language. The HTML must have `{{unsubscribe_url}}` and `{{sender_address}}`.
3. **Test mail**: every language goes to one address. Each edit needs a new test.
4. **Approve**: the button names the number of people. If that number changed since you saw it, nothing is sent.
5. **Pause**, **Resume** or **Cancel the rest** while it runs. The page shows sent, failed, skipped and unsubscribed.

## How it works

- `approve` writes one row per person. Before each mail the plugin checks consent, blocks and the subscription again.
- **At most once.** A row is claimed before its mail goes out. When the connection breaks after the text is out, the row is
  `unknown` and is never sent again.
- A temporary refusal (4xx) is tried up to three times, ten minutes apart. A 5xx answer is `failed`. Five failures in a row
  pause the campaign.
- The unsubscribe page changes nothing on GET, because mail scanners open links. The button and the mail app (RFC 8058) POST.
- There is no open or click tracking.

## Limits

- "Sent" means that the mail server took the mail. Later bounces and complaints are not read back: Brevo blocks those
  addresses itself, and you can add them on **Blocked addresses**.
- **revenuecat-sync knows only what RevenueCat has reported to it.** Right after its install it knows no subscribers. Until
  they are loaded, they look like free users here.
- **After a restore of a backup**, a campaign that was running at the time of the backup starts again, also for people who got
  it since then. Cancel it on **Campaigns** right after the restore.
- One language is two letters. HTML is at most 45,000 characters per language.
- The log keeps user ids, no addresses.
- Asking for consent, and the rules of each country, stay with you.
