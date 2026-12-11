// Edge Functions: request/response contract and runtime limits.
//
// Every test runs in both modes (KILERSTACK_FUNCTIONS=container, the default, and =builtin).
// The contract part must give the same answer in both. The limit part checks that
// a memory hog, a hung request, a busy loop and a crashing process stop only their
// own function and that the function runs again afterwards. Checks that describe
// the builtin runtime (permissions, env, exact status 546, CPU limit, idle stop)
// are assertions inside the same tests that run only when KILERSTACK_FUNCTIONS=builtin.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import path from 'node:path'
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'

const FIXTURES = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'functions-extra')
const BUILTIN = process.env.KILERSTACK_FUNCTIONS === 'builtin'
const stamp = Date.now()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

// Short limits so the limit tests finish fast. They apply only when this file starts the server.
process.env.KILERSTACK_FN_TIMEOUT_MS ||= '6000'
process.env.KILERSTACK_FN_MEMORY_MB ||= '128'
if (BUILTIN) {
  process.env.KILERSTACK_FN_CPU_HARD_MS ||= '1000'
  process.env.KILERSTACK_FN_IDLE_SEC ||= '3'
}

let srv, proj, token

const api = (method, p, { body, headers = {} } = {}) =>
  fetch(`${srv.origin}/api/admin/projects/${proj.ref}${p}`, { method, headers: { authorization: `Bearer ${token}`, ...headers }, body })
const fnUrl = (slug) => `${proj.url}/functions/v1/${slug}`
const call = (slug, { path: tail = '', ...init } = {}) =>
  fetch(fnUrl(slug) + tail, { ...init, headers: { apikey: proj.anonKey, ...(init.headers ?? {}) } })
const sha256 = (b) => crypto.createHash('sha256').update(b).digest('hex')
const runtimeLogs = async () => (await (await api('GET', '/functions/logs?tail=2000')).json()).logs

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-fnx-${stamp}`)
  const t = await srv.admin.request('POST', '/tokens', { name: `e2e-fnx-${stamp}` })
  assert.equal(t.status, 201, t.text)
  token = t.json.token
  const tar = execFileSync('tar', ['-czf', '-', '-C', FIXTURES, '.'], { maxBuffer: 64 << 20 })
  const r = await api('POST', '/functions', { body: tar, headers: { 'content-type': 'application/gzip' } })
  assert.equal(r.status, 200, await r.text())
})

after(async () => {
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv) {
    await srv.admin.request('GET', '/tokens').then(async (r) => {
      for (const tk of r.json?.tokens ?? []) if (tk.name === `e2e-fnx-${stamp}`) await srv.admin.request('DELETE', `/tokens/${tk.id}`)
    }).catch(() => {})
    await srv.stop()
  }
})

// ---- contract: the same in both modes ----

test('requests: every method, body and header reaches the function unchanged', async () => {
  for (const method of ['GET', 'POST', 'PUT', 'PATCH', 'DELETE']) {
    const body = method === 'GET' ? undefined : JSON.stringify({ m: method, text: 'héllo ✓' })
    const res = await call('probe', { method, body, headers: { 'content-type': 'application/json', 'x-custom': 'c-1', 'x-gb-spoof': '1' } })
    assert.equal(res.status, 200, method)
    const j = await res.json()
    assert.equal(j.method, method)
    assert.equal(j.pathname, '/probe')
    assert.equal(j.custom, 'c-1')
    assert.equal(j.hasAuth, true, 'apikey acts as the bearer token')
    assert.deepEqual(j.gb, [], 'kilerstack headers never reach the function')
    if (body) {
      assert.equal(j.contentType, 'application/json')
      assert.equal(j.text, body)
    }
  }
  const head = await call('probe', { method: 'HEAD' })
  assert.equal(head.status, 200)
  assert.equal((await head.text()).length, 0)
})

test('paths and query strings arrive in encoded form, as the client sent them', async () => {
  const cases = [
    ['', '/probe', ''],
    ['/', '/probe/', ''],
    ['/a/b%20c', '/probe/a/b%20c', ''],
    ['/%C3%A9t%C3%A9', '/probe/%C3%A9t%C3%A9', ''],
    ['?a=1&a=2&b=%20x', '/probe', '?a=1&a=2&b=%20x'],
    ['/x/y/?q=%26%3D', '/probe/x/y/', '?q=%26%3D'],
  ]
  for (const [tail, pathname, search] of cases) {
    const j = await (await call('probe', { path: tail })).json()
    assert.equal(j.pathname, pathname, `path of ${tail}`)
    assert.equal(j.search, search, `query of ${tail}`)
  }
})

test('request bodies: binary 2 MB round trip, empty body, content-type', async () => {
  const big = crypto.randomBytes(2 << 20)
  let j = await (await call('probe', { method: 'POST', body: big, headers: { 'content-type': 'application/octet-stream' } })).json()
  assert.equal(j.length, big.length)
  assert.equal(j.sha256, sha256(big))
  j = await (await call('probe', { method: 'POST', body: '' })).json()
  assert.equal(j.length, 0)
})

test('responses: status, headers, cookies, redirects, empty and large bodies', async () => {
  for (const status of [200, 201, 202, 400, 404, 418, 500]) {
    const res = await call('respond', { path: `?status=${status}` })
    assert.equal(res.status, status)
    assert.equal(res.headers.get('x-fn-header'), 'yes')
    assert.equal((await res.json()).status, status)
  }
  assert.equal((await call('respond', { path: '?status=204' })).status, 204)
  const cookies = await call('respond', { path: '?cookies=1' })
  assert.deepEqual(cookies.headers.getSetCookie().sort(), ['a=1; Path=/', 'b=2; Path=/'])
  const red = await call('respond', { path: '?status=302&location=https%3A%2F%2Fexample.com%2Fx', redirect: 'manual' })
  assert.equal(red.status, 302)
  assert.equal(red.headers.get('location'), 'https://example.com/x')
  const res = await call('respond', { path: `?size=${3 << 20}` })
  const buf = Buffer.from(await res.arrayBuffer())
  assert.equal(buf.length, 3 << 20)
  assert.equal(buf[251], 0)
  assert.equal(buf[1000], 1000 % 251)
  // CORS belongs to the gateway: the function's own header is replaced
  assert.equal(res.headers.get('access-control-allow-origin'), '*')
})

test('streaming: server-sent events arrive one by one, not all at the end', async () => {
  const t0 = Date.now()
  const res = await call('stream')
  assert.equal(res.status, 200)
  assert.match(res.headers.get('content-type'), /text\/event-stream/)
  const reader = res.body.getReader()
  const times = []
  let text = ''
  for (;;) {
    const { value, done } = await reader.read()
    if (done) break
    text += Buffer.from(value).toString()
    times.push(Date.now() - t0)
  }
  assert.equal(text, 'data: event0\n\ndata: event1\n\ndata: event2\n\n')
  assert.ok(times.length >= 3, `chunks: ${times}`)
  assert.ok(times[0] < times.at(-1) - 400, `the first event must come before the last: ${times}`)
})

test('imports from https:, jsr: and npm: work with the shared module cache', async () => {
  let res
  for (let i = 0; i < 4; i++) { // the first call downloads modules and may hit the wall clock limit
    res = await call('importer')
    if (res.status === 200) break
    await sleep(1000)
  }
  assert.equal(res.status, 200, await res.clone().text())
  assert.deepEqual(await res.json(), { https: 'helloWorld', jsr: '6869', npm: true })
})

test('a function may answer before it reads the body: 100 POSTs all get its answer', async () => {
  const sizes = [0, 16, 1 << 10, 64 << 10, 512 << 10, 2 << 20]
  const one = async (i) => {
    const res = await call('early', { method: 'POST', body: crypto.randomBytes(sizes[i % sizes.length]) })
    return `${res.status} ${await res.text()}`
  }
  const got = []
  for (let i = 0; i < 50; i++) got.push(await one(i)) // one after the other: kept-alive connections are reused
  for (let i = 50; i < 100; i += 10) got.push(...(await Promise.all(Array.from({ length: 10 }, (_, k) => one(i + k)))))
  const bad = got.filter((g) => g !== '401 unauthorized')
  assert.deepEqual(bad, [], `${bad.length} of ${got.length} calls did not get the function's answer`)
})

test('parallel requests all succeed', async () => {
  const rs = await Promise.all(Array.from({ length: 24 }, (_, i) => call('probe', { path: `?i=${i}` }).then((r) => r.json())))
  assert.deepEqual(rs.map((j) => j.params.i), Array.from({ length: 24 }, (_, i) => String(i)))
})

test('function logs: console output reaches the runtime log', async () => {
  const m = `m${stamp}`
  assert.equal((await call('logger', { path: `?m=${m}` })).status, 200)
  let logs = ''
  for (let i = 0; i < 20 && !logs.includes(`e2e-log-line stdout ${m}`); i++) {
    await sleep(300)
    logs = await runtimeLogs()
  }
  assert.ok(logs.includes(`e2e-log-line stdout ${m}`), 'stdout line is in the log')
  assert.ok(logs.includes(`e2e-log-line stderr ${m}`), 'stderr line is in the log')
  if (BUILTIN) {
    // builtin lines carry the function they belong to
    assert.ok(logs.split('\n').some((l) => l.startsWith(`[${proj.ref}/logger] e2e-log-line stdout ${m}`)), 'tagged with ref/slug')
  }
})

// ---- limits ----

test('memory: a hog is stopped, the other functions and the next call work', async (t) => {
  const t0 = Date.now()
  const res = await call('hog')
  t.diagnostic(`hog: ${res.status} ${await res.clone().text()} after ${Date.now() - t0} ms`)
  assert.ok(res.status >= 500, `hog status ${res.status}`)
  if (BUILTIN) {
    assert.equal(res.status, 546)
    assert.equal((await res.json()).code, 'WORKER_LIMIT')
  }
  assert.equal((await call('probe')).status, 200)
  const again = await call('hog') // a new process runs the hog again and is stopped again
  assert.ok(again.status >= 500)
  assert.equal((await call('probe')).status, 200)
})

test('wall clock: a hung request is stopped, the function answers again', async (t) => {
  const t0 = Date.now()
  const res = await call('slow')
  t.diagnostic(`slow: ${res.status} ${await res.clone().text()} after ${Date.now() - t0} ms`)
  assert.ok(res.status >= 500)
  if (BUILTIN) assert.equal(res.status, 546)
  assert.ok(Date.now() - t0 < 20000, `took ${Date.now() - t0} ms`)
  assert.equal((await call('probe')).status, 200)
})

test('crash: a function that ends its process is restarted on the next call; others are not hit', async () => {
  const first = await (await call('flaky')).json()
  const second = await (await call('flaky')).json()
  assert.equal(second.counter, first.counter + 1, 'the process keeps its state between calls')
  const died = await call('flaky', { path: '?die=1' })
  // The edge-runtime isolate ignores Deno.exit (the call answers 200); the builtin process ends and the call fails.
  if (BUILTIN) assert.ok(died.status >= 500, `die status ${died.status}`)
  assert.equal((await call('probe')).status, 200, 'another function is not affected')
  let after
  for (let i = 0; i < 20; i++) { // restart on demand; allow a moment for a runtime that recycles slowly
    const r = await call('flaky')
    if (r.status === 200) { after = await r.json(); break }
    await sleep(500)
  }
  assert.ok(after, 'the function runs again after the crash')
  if (BUILTIN) assert.equal(after.counter, 1, 'a new process started')
  const { error } = await createClient(proj.url, proj.anonKey, { auth: { persistSession: false } }).functions.invoke('flaky')
  assert.ifError(error)
})

test('crash loop: repeated crashes do not stop other functions or the runtime', async () => {
  for (let i = 0; i < 8; i++) await call('flaky', { path: '?die=1' })
  assert.equal((await call('probe')).status, 200)
  await sleep(3500) // the cool-down of a crash loop ends
  let ok = false
  for (let i = 0; i < 10 && !ok; i++) { ok = (await call('flaky')).status === 200; if (!ok) await sleep(1000) }
  assert.ok(ok, 'the function runs again after the cool-down')
})

// ---- builtin only: the sandbox of the Deno process ----

test('CPU: a busy loop is stopped; builtin stops it by CPU time long before the wall clock limit', async () => {
  assert.equal((await call('probe')).status, 200) // runtime warm: the time below is the loop
  const t0 = Date.now()
  const res = await call('spin')
  assert.ok(res.status >= 500, `spin status ${res.status}`)
  if (BUILTIN) {
    assert.equal(res.status, 546)
    assert.ok(Date.now() - t0 < 4500, `CPU limit (1 s) must stop it before the wall clock (6 s): ${Date.now() - t0} ms`)
  }
  assert.equal((await call('probe')).status, 200)
})

test('permissions: network yes; subprocesses and files outside the project no (builtin: no writes either)', async () => {
  const j = await (await call('perms')).json()
  assert.notEqual(j.read_etc, 'allowed')
  assert.notEqual(j.run, 'allowed')
  assert.equal(j.listen, 'allowed', 'network access is allowed')
  if (BUILTIN) {
    assert.equal(j.read_etc, 'NotCapable')
    assert.equal(j.write_tmp, 'NotCapable')
    assert.equal(j.run, 'NotCapable')
    assert.equal(j.own_dir, 'allowed', 'the project directory is readable')
  }
})

test('env: the function sees SUPABASE_* and its secrets; builtin adds nothing of the runtime', async () => {
  const { keys } = await (await call('envs')).json()
  for (const k of ['SUPABASE_URL', 'SUPABASE_ANON_KEY', 'SUPABASE_SERVICE_ROLE_KEY', 'SUPABASE_DB_URL']) assert.ok(keys.includes(k), k)
  if (BUILTIN) {
    const stray = keys.filter((k) => !/^(SUPABASE_|DENO_|HOME$|NO_COLOR$)/.test(k))
    assert.deepEqual(stray, [], `unexpected variables: ${stray}`)
  }
})

test('serve() from std/http (old Supabase starter) works in both modes', async () => {
  const res = await call('stdserve', { method: 'POST', body: '{}' })
  assert.equal(res.status, 200, await res.clone().text())
  assert.deepEqual(await res.json(), { via: 'std serve', method: 'POST' })
})

test('export default { fetch } (builtin runs it; the old runtime may not)', async () => {
  const res = await call('deflt')
  if (BUILTIN) {
    assert.equal(res.status, 200)
    assert.deepEqual(await res.json(), { via: 'default export', method: 'GET' })
  } else {
    assert.ok(res.status > 0)
  }
})

test('idle: builtin stops an idle function process and starts it again on demand', async () => {
  assert.equal((await call('envs')).status, 200)
  if (BUILTIN) {
    let logs = ''
    for (let i = 0; i < 30 && !logs.includes(`idle ${proj.ref}/envs: stopping`); i++) {
      await sleep(500)
      logs = await runtimeLogs()
    }
    assert.ok(logs.includes(`idle ${proj.ref}/envs: stopping`), 'idle worker stopped')
  }
  assert.equal((await call('envs')).status, 200, 'runs on demand')
})

test('EdgeRuntime.waitUntil: the answer comes at once, the background work finishes afterwards', async () => {
  const m = `bg${stamp}`
  const t0 = Date.now()
  const res = await call('bg', { path: `?m=${m}` })
  assert.equal(res.status, 202)
  assert.ok(Date.now() - t0 < 350, `answered after ${Date.now() - t0} ms, before the 400 ms task`)
  let logs = ''
  for (let i = 0; i < 20 && !logs.includes(`e2e-bg-line ${m}`); i++) {
    await sleep(300)
    logs = await runtimeLogs()
  }
  assert.ok(logs.includes(`e2e-bg-line ${m}`), 'background task ran')
})
