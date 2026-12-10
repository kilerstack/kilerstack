# Changelog

## 0.1.0

First release.

- `create_client` (blocking) and `create_async_client` (asyncio).
- Auth: sign up, password, magic link and OTP, ID token, OAuth URL, anonymous, sessions with storage and background refresh, MFA (TOTP), admin API.
- REST: query builder with filters, ordering, counts, `single`, `maybe_single`, `csv`, `upsert`, `rpc`, `schema`.
- Storage: buckets, files, signed URLs, signed uploads, image transforms, resumable uploads (TUS).
- Functions: `invoke` with JSON, text and binary bodies.
- Realtime: broadcast, presence, Postgres changes, HTTP broadcast, reconnect with back-off.
