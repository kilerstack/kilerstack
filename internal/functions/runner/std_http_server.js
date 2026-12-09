// kilerstack: stand-in for https://deno.land/std@<version>/http/server.ts.
//
// Old Supabase examples start a function with `serve(handler)` from std/http.
// That std code calls Deno.listen and Deno.serveHttp; Deno 2 removed Deno.serveHttp,
// and the worker must receive requests on its own socket anyway. The supervisor maps
// those std URLs to this file, and every entry point here hands the handler to
// Deno.serve, which the worker captures (see worker.js).

function pick(a, b) {
  if (typeof a === 'function') return a
  if (typeof b === 'function') return b
  if (a && typeof a.handler === 'function') return a.handler
  if (b && typeof b.handler === 'function') return b.handler
  throw new TypeError('serve needs a handler function')
}

// serve(handler, options?) resolves at once: `await serve(...)` at the top level
// must not block the import of the function.
export function serve(handler, options) {
  Deno.serve(pick(handler, options))
  return Promise.resolve()
}

export function serveTls(handler, options) {
  return serve(handler, options)
}

export function serveListener(_listener, handler, options) {
  return serve(handler, options)
}

export class Server {
  #handler
  constructor(options) {
    this.#handler = pick(options)
  }
  listenAndServe() {
    return serve(this.#handler)
  }
  listenAndServeTls() {
    return serve(this.#handler)
  }
  serve() {
    return serve(this.#handler)
  }
  close() {}
  get closed() {
    return false
  }
  get addrs() {
    return []
  }
}
