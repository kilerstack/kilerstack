# internal/realtime

Two ways to run Realtime, chosen with `KILERSTACK_REALTIME`:

| Value | What runs | Default |
|---|---|---|
| `container` | One shared Supabase Realtime container (Elixir), every project is one tenant. Described below. | yes |
| `builtin` | A Go server inside the kilerstack process (`builtin/`). No container, no Realtime meta database. See [Built-in server](#built-in-server). | no |

With the switch at `container` nothing of the built-in server runs: no schema change, no extra connection.

## Container mode

One shared Supabase Realtime container in multi-tenant mode. Every kilerstack project is one tenant.

```
supabase-js ── /p/<ref>/realtime/v1/websocket ──> gateway (apikey check, CORS)
                                                     │  Host: <ref>.realtime.kilerstack.internal
                                                     ▼
                                  ks-<instance>-realtime  (127.0.0.1:<first port + 4>)
                                       │ meta DB: kilerstack_realtime (schema _realtime)
                                       └ tenant <ref> ──> database p_<ref> (user supabase_admin)
```

## Pieces

| File | What |
|---|---|
| `register.go` | `init()`: template SQL, gateway prefix, admin route, project hooks |
| `runtime.go` | container spec, meta DB, start and health wait |
| `tenant.go` | tenant API (`PUT/DELETE /api/tenants/<ref>`), slot clean-up, lazy re-registration |
| `proxy.go` | gateway handler: path mapping, Host header, WebSocket pass-through |
| `admin.go` | `GET /api/admin/realtime`: container state, memory, tenants, replication slots |
| `sql/0200_realtime.sql` | template migration: `supabase_realtime_admin` role, `realtime` schema grants, publication |

## Lifecycle

- `OnProjectStart` (create, start, kilerstack boot): start the container if needed, `PUT` the tenant. Idempotent.
  A failure is logged. The first realtime request of that project tries again (at most every 10 s).
  Realtime never blocks project creation.
- `OnProjectStop`: delete the tenant and its slots.
- `OnProjectDelete`: delete the tenant, fence the database (`allow_connections false`, end sessions), drop slots.
  An online client makes Realtime reconnect. A reconnect would recreate the slot and `DROP DATABASE` would fail.

## Gateway paths

Like Kong in Supabase:

| Public | Container |
|---|---|
| `/realtime/v1/websocket`, `/realtime/v1/longpoll` | `/socket/websocket`, `/socket/longpoll` |
| `/realtime/v1/api/broadcast` | `/api/broadcast` |
| anything else | 404 (the tenant admin API `/api/tenants` is never exposed) |

The apikey stays in the query string, because Realtime reads it from there.

## Settings that matter

- Image `public.ecr.aws/supabase/realtime:v2.181.0` (constant `Image`).
- Tenant DB user is `supabase_admin`. Realtime creates its schema in `p_<ref>` when the tenant is registered
  (98 migrations, about 0.2 s).
- Secrets (`API_JWT_SECRET`, `DB_ENC_KEY`, `SECRET_KEY_BASE`) derive from `KILERSTACK_DB_PASSWORD` with HMAC.
  No extra file. A new DB password recreates the container; kilerstack registers every tenant again at start.
- CDC slot per tenant: `gb_rt_<ref>_` (Realtime appends `_` and `SLOT_NAME_SUFFIX`). Slot names are cluster-wide,
  so each tenant needs its own name.
- Postgres needs `max_replication_slots` above the project count. Core sets 32 (`bootstrap.go`).
- BEAM flags `+S 2:2 +A 8 +sbwt none ...` keep memory low (see below).

## Measured (2026-12-08, Mac arm64, 16 cores, Docker 29)

| State | Realtime container RAM | Postgres connections from Realtime |
|---|---|---|
| Empty, default BEAM flags | 219 MB | - |
| Empty, flags above | 135-150 MB | - |
| 4 tenants registered, no client | 209 MB | 3 per tenant |
| 3 projects x 5 clients (CDC + broadcast + presence) | 210 MB | 4 per tenant + 1 walsender, 5 in the Realtime meta DB |

The first estimate was ~250 MB. The pool settings `subs_pool_size` and `subcriber_pool_size` (1 each) cut the
connections per tenant from 7 to 4. With PostgREST (3) and GoTrue (3) one project costs about 11 connections.
A server with fewer cores starts fewer BEAM schedulers and should use less memory.

## WAL and slots

Both Realtime slots are **temporary**: they exist only while Realtime holds the connection, so a dead or stopped
Realtime cannot make WAL pile up. While connected, the poller reads 500 changes every 100 ms and the slot releases WAL.
`max_slot_wal_keep_size=2GB` stays as the last guard. The e2e test writes a burst to a table and waits until the
slot retains less than 1 MB. `GET /api/admin/realtime` lists slots with the WAL they retain.

## Known limits

1. **Database-triggered broadcast** (`realtime.send()`, `realtime.broadcast_changes()`) works for **one tenant at a time**.
   Realtime opens a second slot named `supabase_realtime_messages_replication_slot_` + `SLOT_NAME_SUFFIX`.
   The suffix is one env value for the whole container, so the name is the same for every tenant.
   The first tenant holds the slot; the others log `replication_slot_in_use`.
   `postgres_changes`, client broadcast, presence and private channels are not affected.
   orbit and weavespec use only `postgres_changes`. If a project needs database broadcasts, give it its own container.
2. A private channel can fail its first join with `MissingPartition` on a brand new project
   (Realtime creates the day partition of `realtime.messages` on demand). supabase-js retries and the second join works.
3. On a tenant without subscribers, `SUBSCRIBED` can arrive before the slot and the `realtime.subscription` row exist.
   A row written in that window is not delivered. The same happens on Supabase cloud for a cold tenant.
4. Registering a tenant again (`PUT`) disconnects its sockets. This only happens at start and boot.
5. A crashed container restarts by itself (`--restart unless-stopped`). A removed container comes back at the
   next project start or kilerstack boot.

## Built-in server

`KILERSTACK_REALTIME=builtin` runs the server in package `builtin`. Switching is per instance. When kilerstack starts
in `builtin` mode it stops the Realtime container once (the container stays, `container` mode starts it again).
A project keeps its data: the built-in server uses the same `realtime` schema, so the container can take over again
without running its migrations.

```
supabase-js ── /p/<ref>/realtime/v1/websocket ──> gateway (apikey check, CORS)
                                                     │  serveBuiltin (builtin_mode.go)
                                                     ▼
                         builtin.Server ── tenant <ref> ── sockets, channels, presence, broadcast fan-out
                                              │                 │
                                              │                 └ LISTEN kilerstack_realtime   (database broadcasts)
                                              └ replication worker: 1 connection, 1 temporary wal2json slot gb_rt_<ref>_
                                                 realtime.subscription rows  ──> realtime.list_changes_sync (apply_rls)
```

### Needs

The Postgres image must have the `wal2json` output plugin and run with `wal_level=logical` and enough
`max_replication_slots` (core sets 32). The pinned `supabase/postgres` image has all three. An image of your own must ship wal2json.
The schema install creates the roles `supabase_realtime_admin` and `dashboard_user` when they are missing.

### Files

| File | What |
|---|---|
| `builtin_mode.go` | glue: tenant registration, schema install, slot clean-up, gateway routing, admin memory text |
| `builtin/ws.go` | RFC 6455 server (handshake, frames, ping/pong, close codes). Standard library only. |
| `builtin/proto.go` | Phoenix frames: vsn 1.0.0 (JSON object), vsn 2.0.0 (JSON array, binary user broadcast kinds 3 and 4) |
| `builtin/conn.go` | socket: read loop, write queue, heartbeat, join/leave dispatch |
| `builtin/channel.go` | join (token, private check, postgres_changes), access_token, broadcast, expiry |
| `builtin/presence.go` | track, untrack, presence_state, presence_diff |
| `builtin/broadcast.go`, `rest.go` | fan-out, `POST /api/broadcast` (batch and `/<topic>/events/<event>`), replay query |
| `builtin/cdc.go` | replication worker: slot, polling of the WAL position, subscriptions, dispatch |
| `builtin/msgs.go` | `LISTEN` for `realtime.send` / `realtime.broadcast_changes` / inserts into `realtime.messages` |
| `builtin/db.go` | schema install, message partitions, `realtime.authorize` for private channels |
| `builtin/sql/realtime_schema.sql` | the Supabase Realtime v2.181.0 `realtime` schema (Apache-2.0, see NOTICE) |
| `builtin/sql/kilerstack_ext.sql` | the `NOTIFY` trigger on `realtime.messages` |

### How the parts work

- **Protocol.** Replies and pushes follow the traces of the Elixir server: `phx_reply` with `postgres_changes` bindings,
  `system` messages (`Subscribed to PostgreSQL`, errors), `presence_state` after the join, `phx_close` after a leave,
  `phx_close` after a bad token refresh. Join errors use the same texts (`MalformedJWT: ...`, `JwtSignatureError: ...`,
  `InvalidJWTToken: Token has expired N seconds ago`, `Unauthorized: You do not have permissions to read from this Channel topic: x`)
  and answer after `ErrorBackoff` (1 s) so a client that rejoins in a loop is slowed down. A join runs in its own goroutine:
  heartbeats and other channels do not wait for it.
- **vsn 2.0.0 broadcasts** go out as binary frames of kind 4 (what the Elixir server sends), vsn 1.0.0 gets JSON text.
- **postgres_changes.** Every binding is one row in `realtime.subscription` (own uuid). The worker reads the slot with
  `realtime.list_changes_sync` when `pg_current_wal_flush_lsn()` moved (checked every 10 ms). Supabase's `apply_rls` runs
  the filters and the RLS check for each subscriber with its claims, and builds `columns`, `record` and `old_record`
  (replica identity rules, 400/401/413 error rows). The worker only maps subscription ids to channels.
  Filters: `eq neq lt lte gt gte in like ilike is match imatch isdistinct`, `not.` prefix, several conditions with `,`.
  `select` (column list) is passed to `apply_rls`. No `table` means every published table of the schema (at join time).
- **No lost rows after SUBSCRIBED.** The join reply is sent after the slot exists and the subscription rows are
  committed, and the `LISTEN` of the tenant is active. The Elixir server answers first and creates both later.
  A rejected binding (table not in the publication, bad column) still joins and sends a `system` error, like Elixir;
  with `postgres_changes_options.wait` the join fails with `RealtimeDisabledForConfiguration: ...`.
- **Slots.** One temporary slot per project while it has a postgres_changes subscriber. It goes away with the connection
  (crash safe), when the last subscriber is gone for 30 s, and at project stop and delete (`dropSlots`, same code as the container).
- **Database broadcast.** A trigger on `realtime.messages` sends `NOTIFY`; no second slot, so all projects can use it
  (the container serves one project at a time). A payload over 7 kB or binary: the server reads the row.
- **Private channels.** `realtime.authorize` (the Supabase function) probes the RLS policies of `realtime.messages` as the
  subscriber's role: read and write rights for `broadcast` and `presence`. The check runs at join and again at `access_token`.
  The day partitions of `realtime.messages` (yesterday to three days ahead) are created when the first channel of a tenant
  joins, again before a private check or a stored message, and every hour while the tenant is active. Partitions older than
  three days are dropped. A project nobody connects to has none, so `pg_restore --clean` of a backup into a new project works
  (restoring over existing partitions fails with "cannot drop inherited constraint"). The container creates them on demand and
  fails the first private join of a new project.
- **Settings** (Realtime > Settings): concurrent users, events and joins per second, channels per client, private only,
  presence enabled. They are read when the tenant registers and apply at once when saved.
- **Memory** shown by `GET /api/admin/realtime` is the heap of the whole kilerstack process, because there is no container.
  `mode`, `sockets` and `channels` are new fields.

### Measured (2026-12-09, Mac arm64, 16 cores, Docker 29, `e2e/bench/realtime-bench.mjs`)

1000 WebSockets, each in a channel with a `postgres_changes` binding, broadcast and presence; fresh server per row.
Memory is RSS of the kilerstack process, and for the container its `docker stats` value (the container only exists in `container` mode).

| | `container` | `builtin` |
|---|---|---|
| Idle, one project registered | container 186 MiB + kilerstack 53 MiB | kilerstack 36 MiB |
| 1000 subscribers | container 314 MiB + kilerstack 151 MiB (the gateway holds 2000 proxied sockets) | kilerstack 94 MiB |
| Row insert (PostgREST) to `postgres_changes` event, 1 subscriber, p50 / p95 | 275 ms / 430 ms | 20 ms / 68 ms |
| Same with 1000 subscribers on the table, p50 / p95 | 355 ms / 615 ms | 43 ms / 78 ms |
| REST broadcast to socket, p50 / p95 | 4 ms / 14 ms | 1.5 ms / 4.6 ms |
| Time to join 1000 sockets | 3 s | 4.5-7 s |

The times include the HTTP insert (about 6 ms). With 1000 subscribers on one table `apply_rls` runs its loop 1000 times per
change; that cost is the same SQL in both modes. The built-in numbers need `max_concurrent_users` raised: the default is 500.

### Not implemented (open)

- `/realtime/v1/longpoll` answers 404. realtime-js uses WebSocket only.
- `persist[ttl]` of a stored broadcast is ignored (the message is stored without expiry; partitions older than 3 days are dropped).
- A binary broadcast to a vsn 1.0.0 receiver is dropped (the Elixir server cannot send it either).
- Tenants run in one process. There is no cluster mode.
- `postgres_changes` with no `table` subscribes the tables published when the channel joins, not tables added later.

## Row level security and fast changes (both modes)

For an INSERT or UPDATE on a table with RLS, the check `realtime.apply_rls` (Supabase's own SQL, used by both the
Elixir container and the builtin server) reads the row again **from the table** by its primary key, as each subscriber.
If the row was deleted (or changed so that the policy no longer matches) before the change was processed, that
subscriber does not get the INSERT or UPDATE event. The DELETE event still arrives. Supabase Realtime behaves the same way.
The builtin server reads the WAL every 10 ms, which keeps this window small but not zero.
Do not rely on seeing every intermediate state of a row that changes many times within milliseconds.
