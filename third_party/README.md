# Third-party code in this repository

kilerstack does not vendor large third-party programs. This file lists the code
that was taken or adapted from another project. Each entry keeps its licence
header in the file itself.

| Where | Source | Version | Licence | What and how it changed |
|---|---|---|---|---|
| `internal/realtime/builtin/sql/realtime_schema.sql` | [supabase/realtime](https://github.com/supabase/realtime) | v2.181.0 | Apache License 2.0, Copyright Supabase, Inc. | The `realtime` schema (types, tables, functions `apply_rls`, `list_changes_sync`, `settled_changes`, `authorize`, `send`, `send_binary`, `broadcast_changes`, ...) that Realtime creates in a tenant database. Dumped from a running tenant and made idempotent. The statements are unchanged. |

The wire format that `realtime-js` and `@supabase/phoenix` speak (Phoenix channels, serializer versions
1.0.0 and 2.0.0) is a public protocol. The Go server in `internal/realtime/builtin` implements it from the client
code and from recorded traces of the Elixir server; it contains no Elixir or JavaScript source.
