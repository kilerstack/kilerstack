# Changelog

## 1.0.0

- First version: queues and jobs with a doubling backoff and a dead state, the exports `enqueue`, `claim`, `complete`
  and `fail` (claims use `FOR UPDATE SKIP LOCKED`), a cron worker that POSTs due jobs to their target with an HMAC
  signature, a reaper for expired leases, retention, the HTTP function `api` (service_role), and the panel page
  **Jobs** (stats, tabs by status, retry and cancel, queue settings).
