# Changelog

## 0.1.0

First version. Not published yet.

- Client: `NewClient`, options, typed `*APIError` and `*FunctionsError`.
- Auth: sign-up, password and OTP sign-in, ID token sign-in, OAuth URL and `SessionFromURL`, sign-out scopes,
  `GetUser`, `UpdateUser`, password recovery, `SetSession`, `RefreshSession`, auto refresh, auth events,
  pluggable session storage, TOTP MFA, admin API.
- Data API: select, insert, update, upsert, delete, all filters, order, limit, range, single, maybeSingle,
  counts, CSV, RPC, schemas.
- Storage: buckets, upload, update, download, list, remove, move, copy, info, public and signed URLs,
  signed uploads, image transforms, resumable (TUS) uploads.
- Functions: `Invoke`.
- Realtime: broadcast, presence, `postgres_changes`, heartbeat, reconnect with rejoin, token updates.
- No dependency outside the Go standard library (it has its own small WebSocket client).
