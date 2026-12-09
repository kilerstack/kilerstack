# Security policy

## Report a vulnerability

Please do not open a public issue. Use GitHub's private reporting:
**Security > Report a vulnerability** on this repository.

Include the affected version or commit, the steps to reproduce and the impact you expect.
We aim to answer within 7 days and to agree on a disclosure date with you.

## Scope

kilerstack is meant for **your own projects on your own server**. All projects on one server share Postgres roles,
and Edge Functions get a database URL with wide rights. Isolation against a hostile project owner is out of scope.

In scope, for example:

- Bypassing the API key check, row level security or the rate limits through the gateway.
- Reaching the panel or the admin API without signing in, CSRF, XSS in the panel.
- Leaking secrets (JWT secrets, SMTP passwords, service keys) to the browser or to logs.
- A project reaching another project's data through the public API.

## Supported versions

kilerstack has no releases yet. Fixes go to `main`.
