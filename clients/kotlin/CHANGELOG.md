# Changelog

## 0.1.0

First version.

- Auth: sign-up, password, OTP and magic link, OAuth URL and redirect handling, anonymous sign-in, refresh, sessions in a pluggable storage, automatic refresh, TOTP multi-factor, admin API.
- REST: query builder with filters, ordering, paging, counts, `single`, `maybeSingle`, CSV, upsert, `rpc`, other schemas, typed results with kotlinx.serialization.
- Storage: buckets, upload (bytes, file, stream), download, list, move, copy, remove, public and signed URLs, signed uploads, image transforms, resumable uploads (TUS).
- Functions: `invoke` with JSON, text and binary bodies, typed errors.
- Realtime: broadcast, presence and database changes over Phoenix channels, heartbeat, reconnect with backoff, token refresh.
- 76 unit tests and 36 integration tests against a real server.
