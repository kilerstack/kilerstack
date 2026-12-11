# Plugin UI SDK

`ui.ts` is the TypeScript SDK of server-driven plugin pages (component catalog version 1, see
[docs/plugins.md](../../docs/plugins.md#server-driven-pages)). It has:

- types for every component and for the call and the answer;
- builders that return the plain JSON (`page`, `stats`, `table`, `form`, `field.text(...)`, `button`, `toast`, ...);
- `handler(fn)` (wraps `Deno.serve`) and `respond(fn)` (the request handler alone): they parse the call,
  run `fn({page, action, values, state, target, user, db})`, check the basic shape and answer JSON. A thrown
  error becomes an error box and a toast.

Function directories are standalone, so each ui function has its own copy of `ui.ts`:
`kilerstack plugin new` puts it there. To update a plugin, copy the file again.

`example.ts` is a small ui function that uses the SDK; `deno check example.ts` checks both files.

This directory is not a plugin: the catalog index skips it (no manifest).
