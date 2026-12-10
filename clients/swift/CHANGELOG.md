# Changelog

## 0.1.0

First release.

- `KilerstackClient` with `auth`, `from`/`rpc`/`schema` (REST), `storage`, `functions` and `realtime`.
- Auth: sign up, password sign-in, OTP, ID token, anonymous, OAuth URL, sessions with automatic refresh,
  session storage (memory and Keychain), `authStateChanges`, TOTP MFA, admin API.
- REST: the PostgREST query builder with filters, modifiers, counts, `single`, `maybeSingle`, CSV and RPC.
- Storage: buckets, upload (data and file), download, list, move, copy, remove, public and signed URLs,
  signed uploads, image transforms, resumable uploads (TUS).
- Functions: JSON, text and binary bodies. Typed errors.
- Realtime: broadcast, presence and Postgres changes over WebSocket, heartbeat, reconnect with rejoin, `setAuth`.
