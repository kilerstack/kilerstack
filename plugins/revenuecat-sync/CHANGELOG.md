# Changelog

## 1.1.0

- Panel page **Subscribers** from a ui function (`revenuecat-sync-ui`, reachable only from the panel): search by
  user id or RevenueCat app user id, the stored entitlements, "Refresh from RevenueCat" and a chart of webhook
  events per day (14 days).
- The refresh code moved to `functions/refresh/sync.ts`; the ui function has a copy of it. No change in behavior.

## 1.0.0

- First version: webhook (constant-time Authorization check, idempotent by event id, out-of-order events ignored,
  all subscription event types and TRANSFER), status and refresh for the signed-in user, `is_premium(uuid, text)`
  exported for RLS, daily pruning of raw events, Overview page.
