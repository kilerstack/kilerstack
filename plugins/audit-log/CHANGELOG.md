# Changelog

## 1.0.0

- First version: an append-only table with a SHA-256 hash chain, the export `write` (actor from the JWT claims), the
  function `write` (service_role), the row trigger `capture` for tables you add to the manifest (changed columns only,
  redacted columns), `verify`, a retention job that writes its deletion to the chain, and the panel page **Audit log**
  (search, paging, details with the current row, entries per day, verify, CSV).
