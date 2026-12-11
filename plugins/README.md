# Plugin catalog

This directory is the catalog that ships inside the kilerstack binary. The panel page
"Plugins > Catalog" and `POST /api/admin/projects/{ref}/plugins/install-from-catalog` read it.
The standard is in [docs/plugins.md](../docs/plugins.md).

Plugins:

| Plugin | What it does |
|---|---|
| [app-config](app-config/README.md) | Force update, maintenance mode, feature flags with percent rollout and remote config values, from one public function. |
| [account-deletion](account-deletion/README.md) | Store-required in-app account deletion: a grace period, optional approval, deletion from `auth.users` with cascade, an anonymous audit. |
| [revenuecat-sync](revenuecat-sync/README.md) | Subscriptions from RevenueCat webhooks, and `is_premium(user)` for the app's RLS policies. |
| [fcm-push](fcm-push/README.md) | Device tokens and push notifications through Firebase Cloud Messaging (HTTP v1). |

Install one into a project: `kilerstack plugin install <id> --project <ref>`, or the panel page "Plugins > Catalog".
Each plugin has an e2e test, `e2e/plugin-<id>.test.mjs` (builtin functions runtime).

Layout:

```
plugins/
  index.json        generated: id, name, version, summary, permissions, sha256, size per plugin
  <id>/             one directory per plugin, with the package layout of the standard
```

Add or change a plugin:

1. Put the package in `plugins/<id>/` (the directory name is the plugin id): `kilerstack-plugin.yaml`, `sql/`,
   `functions/<slug>/index.ts` (each one standalone), `README.md`, `CHANGELOG.md`, `test/health.sql`.
2. Check it: `kilerstack plugin lint plugins/<id>`.
3. Write the e2e test `e2e/plugin-<id>.test.mjs` with `e2e/helpers/plugins.mjs`. A test that needs an outside
   service runs a local mock and installs a copy of the plugin whose `net:` list names the mock; the shipped manifest
   never names a test host.
4. Write the index again: `kilerstack plugin index plugins`.
5. Commit the directory and `index.json` together. A change to a released plugin needs a new `version` and, for SQL,
   a new migration file (a recorded file never runs again).

`go test ./internal/plugin` fails when `index.json` does not match the directories. The SHA-256 is the hash of
the deterministic `.tar.gz` that `kilerstack plugin pack plugins/<id>` writes.

## A plugin with a UI

A page in the panel can be declarative (`blocks:` in the manifest) or drawn by a **ui function**: the function
answers a tree of blocks as plain JSON, the panel validates it and draws it with its own components (forms,
editable tables, tabs, dialogs, charts). No plugin code runs in the panel. The catalog and the protocol:
[docs/plugins.md](../docs/plugins.md#server-driven-pages).

1. Start from `kilerstack plugin new <id>`: it writes a manifest with a ui function and its page, and copies the SDK
   (`sdk/ui.ts`) into `functions/ui/`.
2. In the manifest: `functions: [{slug: ui, ui: true}]` and `ui.pages: [{id: main, title: Main, function: ui}]`.
   Links to outside hosts need `ui.allow_links`.
3. Write the function with the SDK: `handler(async ({action, values, state, db}) => answer([...blocks], {toast}))`.
   `db` is the plugin login. Treat `action` and `values` as user input.
4. Run `kilerstack plugin dev . --project <ref>` and open the page in the panel: every save redeploys.
5. When `sdk/ui.ts` changes, copy it into every ui function directory (`go test ./internal/cli` checks the copies).

The four plugins here are examples: app-config (an editable table, a JSON form), account-deletion (tabs, paging, row
actions, a detail dialog), revenuecat-sync (a search form, a card, a bar chart) and fcm-push (a user picker, the result
per device, a line chart).

A plugin in this catalog follows the quality bar of the standard: a README with every permission and why, a
health check when it depends on an outside service, and an e2e test.
