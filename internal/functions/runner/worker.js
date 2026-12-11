// kilerstack function worker. One Deno process runs one function of one project.
//
// The supervisor (supervisor.go) starts it as
//
//   deno run <permissions> worker.js <unix socket path> <entry file URL>
//
// 1. Replace Deno.serve with a function that only records the handler, so a
//    function written for Supabase Edge Functions (Deno.serve(handler)) runs
//    unchanged. `export default { fetch }` and `export default handler` work too.
// 2. Import the function. A failure to load prints the error and exits with code 3.
// 3. Listen on the unix socket and call the handler with a Request whose URL is
//    http://<host>/<slug>/<rest>?<query>, like the Supabase runtime.
//
// The permissions of the process are set by the supervisor: network, read of the
// project directory and the module cache, write of the socket path only.

const [sock, entry] = Deno.args
const realServe = Deno.serve.bind(Deno)

let handler = null

function captureServe(...args) {
  let h
  if (typeof args[0] === 'function') h = args[0]
  else if (typeof args[1] === 'function') h = args[1]
  else if (args[0] && typeof args[0].handler === 'function') h = args[0].handler
  else throw new TypeError('Deno.serve needs a handler function')
  handler = h
  const finished = new Promise(() => {})
  return {
    finished,
    ref() {},
    unref() {},
    shutdown: () => Promise.resolve(),
    addr: { transport: 'tcp', hostname: '0.0.0.0', port: 8000 },
    [Symbol.asyncDispose]: () => Promise.resolve(),
  }
}
Object.defineProperty(Deno, 'serve', { value: captureServe, configurable: true, writable: true })

// Supabase functions use EdgeRuntime.waitUntil(promise) for work after the response.
// The process lives on after the response (it stops after the idle time), so the
// promise runs on; this only keeps its errors out of the crash path.
globalThis.EdgeRuntime = {
  waitUntil(p) {
    Promise.resolve(p).catch((e) => console.error('waitUntil:', e?.stack ?? e))
  },
}

// A stray rejection or timer error must not kill the worker (the supervisor
// restarts it, but in-flight requests would fail).
globalThis.addEventListener('unhandledrejection', (e) => {
  e.preventDefault()
  console.error('Uncaught (in promise)', e.reason)
})
globalThis.addEventListener('error', (e) => {
  e.preventDefault()
  console.error('Uncaught', e.error ?? e.message)
})

try {
  const mod = await import(entry)
  if (!handler && mod.default) {
    if (typeof mod.default === 'function') handler = mod.default
    else if (typeof mod.default.fetch === 'function') handler = mod.default.fetch.bind(mod.default)
  }
  if (!handler) throw new Error('the function did not call Deno.serve() and has no default export with fetch')
} catch (e) {
  console.error('[fnd-boot-error]', e?.stack ?? e)
  Deno.exit(3)
}

function json(status, body) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

// req.url of a unix socket request is not the URL the client used: rebuild it
// from the Host header and the path (kept in encoded form).
function target(req) {
  const raw = req.url
  const at = raw.indexOf('/', raw.indexOf('://') + 3)
  const pathAndQuery = at < 0 ? '/' : raw.slice(at)
  const host = req.headers.get('host') || 'localhost'
  const proto = req.headers.get('x-forwarded-proto') || 'http'
  return `${proto}://${host}${pathAndQuery}`
}

realServe({ path: sock, onListen() {} }, async (req, info) => {
  const url = target(req)
  if (new URL(url).pathname === '/__fnd/ping') return new Response('ok')
  // Keep the original request object (Deno.upgradeWebSocket needs it) and fix its URL.
  let forwarded = req
  try {
    Object.defineProperty(req, 'url', { value: url, configurable: true })
  } catch {
    const noBody = req.method === 'GET' || req.method === 'HEAD'
    forwarded = new Request(url, {
      method: req.method,
      headers: req.headers,
      body: noBody ? undefined : req.body,
      signal: req.signal,
      // @ts-ignore duplex is required for a streamed body
      duplex: 'half',
    })
  }
  let res
  try {
    res = await handler(forwarded, info)
    if (!(res instanceof Response)) {
      console.error('The function handler did not return a Response')
      res = json(500, { code: 'WORKER_ERROR', message: 'The function handler did not return a Response' })
    }
  } catch (e) {
    console.error(e?.stack ?? e)
    res = json(500, { code: 'WORKER_ERROR', message: e?.message ?? String(e) })
  }
  await drain(forwarded, res)
  return res
})

// A function may answer without reading the request body (an auth check, for
// example). Deno closes the connection when such an answer is sent while the
// body is not fully read. The supervisor may still be sending that body, or may
// reuse the connection for the next request: either request then failed with 502
// (Go's transport reports the write error, not the answer, and cannot resend a
// body). So the worker reads and drops the unread body before the answer goes
// out. Any body the function started to read, or returned as the response body,
// is left alone, and so is an upgraded request (WebSocket), whose body must not
// be touched. The wall clock limit bounds a body that never ends.
async function drain(req, res) {
  if (res.status === 101) return
  try {
    const body = req.body
    if (!body || req.bodyUsed || body.locked || res.body === body) return
    await body.pipeTo(new WritableStream())
  } catch {
    // the client went away
  }
}
