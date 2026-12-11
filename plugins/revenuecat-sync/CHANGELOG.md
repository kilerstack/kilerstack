# Changelog

## 1.0.0

- First version: webhook (constant-time Authorization check, idempotent by event id, out-of-order events ignored,
  all subscription event types and TRANSFER), status and refresh for the signed-in user, `is_premium(uuid, text)`
  exported for RLS, daily pruning of raw events, Overview page.
