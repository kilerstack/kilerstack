# notes-demo

Test plugin of the kilerstack e2e suite (`e2e/plugins.test.mjs`). Not for real projects.

Client API: `POST /functions/v1/notes-demo-api` with `{"body": "..."}` adds a note (verify_jwt);
`GET` returns the count, the greeting setting and whether the secret is set.
`/functions/v1/notes-demo-probe` (no JWT) runs the permission probes the test checks.

Permissions and why:

- `read:auth.users(id,email)`: the probe shows that only these two columns are readable.
- `read:public.plugin_e2e_inbox`, `write:public.plugin_e2e_inbox(seen_by_plugin)`: the trigger marks inbox rows.
- `net:example.com`: replaced by the test with a local listener.
- `exports: plugin_notes_demo.note_count_for(text)`: the app's roles may call it (an RLS policy in the test does).
- `cron`: `tick` writes a row every 2 seconds; `forbidden` reads a table it may not read and must fail.
