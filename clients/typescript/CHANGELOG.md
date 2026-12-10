# Changelog

## 0.1.0

First release.

- Auth: sign up, password, OTP and magic link, OAuth URL, anonymous, ID token, MFA (TOTP), session storage, automatic refresh, admin calls.
- REST: query builder for PostgREST (filters, modifiers, count, single, csv, upsert, rpc, schemas).
- Storage: buckets, objects, signed URLs, signed uploads, image transforms, resumable (TUS) upload.
- Functions: `invoke` with JSON, text and binary bodies and typed errors.
- Realtime: broadcast, presence and `postgres_changes` over Phoenix channels, with heartbeat and reconnect.
