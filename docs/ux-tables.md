# Table Editor (module `tables_*`)

Panel screen `/projects/<ref>/tables`. Owner prefix `tables_`. Spec: `docs/ux-research/editors-settings.md` section 1.

## What it does

| Area | Behavior |
|---|---|
| Sidebar | Schema select, `New table`, search, sort + entity-type filter menu, table list with RLS icons, row menu (copy name/schema, edit, duplicate, view policies, export CSV/JSON/SQL, delete). |
| Tabs | Open tables. State is in the URL (`open=a,b`, `table=a`). The `+` tab shows the list. |
| Toolbar | Filter box, `Sort` (3 rules), RLS policy badge (opens the policies view), `Role` picker, `...` menu (Realtime, edit, duplicate, export, delete), refresh, `Insert` (row, column). |
| Grid | Checkbox column, key and link icons, column types, sticky header, row menu, right-click menu, double click edits, server-side paging (`Page n of m`, rows per page, record count), `Data` / `Definition` switch. |
| Sheets | Insert row, Edit row, Duplicate row, New table (+ foreign key panel, live SQL, Unsaved changes dialog), Insert column, Edit table. State is in the URL (`new=row\|table\|column`, `edit=table\|<key>`). |
| Definition | `CREATE TABLE`, constraints, indexes, RLS, policies, comment, Realtime. Read only, with `Open in SQL Editor`. |

## URL state

`schema`, `table`, `open`, `view` (`data` default, `definition`, `policies`), `page`, `size` (25, 50, 100, 500), `sort=col:dir,col:dir`,
`f=col.op.value` (repeat), `role` (`postgres` default, `anon`, `authenticated`), `uid`, `exact=1`.
Filter operators: `eq neq gt gte lt lte like ilike is in`, and `*.search.text` for all columns.
The filter box accepts `age > 30`, `name ilike %bob%`, `deleted_at is null`, or plain text (search).

## Role (RLS)

`Role` = `anon` or `authenticated` runs the query in one read-only transaction with `SET LOCAL ROLE` and
`request.jwt.claims` (`sub` and `email` for a chosen user). The transaction always ends with ROLLBACK.
Writes as `anon` or `authenticated` run the same way and are rolled back too: the sheet reports what row level security decided
("Tested as anon ... Nothing was saved"). Writes as `postgres` commit. A missing table privilege shows the real `permission denied`.

## Admin API (new, `internal/dbadmin/tables_*.go`)

| Route | What |
|---|---|
| `GET db/tablemeta ?schema&name` | columns (type, PK, unique, FK, enum, array), constraints, indexes, policies, RLS, Realtime, Editable |
| `GET db/definition` | text/plain SQL of the table |
| `GET db/grid ?schema&table&page&size&sort&f&role&user&exact&key` | rows with row keys, count (exact, or planner estimate for big tables) |
| `POST db/row` | `insert`, `update`, `delete` with typed parameters (`value`, `null`, `default`). Keys are the primary key or `ctid`. |
| `GET db/export ?format=csv\|json\|sql&key=...` | file download |
| `GET db/users ?q`, `GET db/types` | role picker users, custom types for the type picker |

DDL for the sheets is built by `BuildTableSQL`, `BuildAddColumnSQL`, `BuildEditTableSQL`, `BuildDuplicateSQL`, `BuildDropTableSQL`
and runs through `sql/run` as `postgres`.

## Not in this version

CSV import, inline cell editing, column freeze and resize, `Edit column`, sidebar collapse, drag to reorder columns, `Mark as sensitive`.

Tests: `go test ./internal/dbadmin ./internal/panel` and `cd e2e && node --test panel-tables.test.mjs`.
