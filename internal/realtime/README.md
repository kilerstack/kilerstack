# internal/realtime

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
