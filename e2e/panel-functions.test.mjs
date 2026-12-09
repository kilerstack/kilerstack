// Panel acceptance: Edge Functions screens (list, deploy by upload, Overview counters, Logs, Code,
// Settings, Test panel, Secrets). Every action goes through the panel (session + CSRF); results are
// checked with the real supabase-js client and the admin API.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import fs from 'node:fs'
import path from 'node:path'
import zlib from 'node:zlib'
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { DATA_DIR } from './helpers/env.mjs'
import { panelSession, text } from './helpers/panel.mjs'

const FIXTURES = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'functions')
const opts = { auth: { persistSession: false, autoRefreshToken: false } }
const stamp = Date.now()
const password = 'Passw0rd!e2e-pfn'
const sha12 = (s) => crypto.createHash('sha256').update(s).digest('hex').slice(0, 12)

let srv, proj, p, anon, token
const base = () => `/projects/${proj.ref}/functions`
const fn = (slug) => `${base()}/${slug}`
const pack = (dir) => execFileSync('tar', ['-czf', '-', '-C', dir, '.'], { maxBuffer: 64 << 20 })
const deploy = (buf, verify = '1') => p.body(`${base()}/_deploy?verify_jwt=${verify}`, 'POST', buf)
const admin = (method, rest, body) => srv.admin.request(method, `/projects/${proj.ref}/functions${rest}`, body)

/** A minimal zip writer (stored entries). mode 0o120777 marks a symlink. */
function zipOf(entries) {
  const locals = [], central = []
  let offset = 0
  for (const e of entries) {
    const name = Buffer.from(e.name), data = Buffer.from(e.data ?? '')
    const crc = zlib.crc32(data)
    const lh = Buffer.alloc(30)
    lh.writeUInt32LE(0x04034b50, 0); lh.writeUInt16LE(20, 4); lh.writeUInt32LE(crc, 14)
    lh.writeUInt32LE(data.length, 18); lh.writeUInt32LE(data.length, 22); lh.writeUInt16LE(name.length, 26)
    locals.push(lh, name, data)
    const ch = Buffer.alloc(46)
    ch.writeUInt32LE(0x02014b50, 0); ch.writeUInt16LE((3 << 8) | 20, 4); ch.writeUInt16LE(20, 6)
    ch.writeUInt32LE(crc, 16); ch.writeUInt32LE(data.length, 20); ch.writeUInt32LE(data.length, 24); ch.writeUInt16LE(name.length, 28)
    ch.writeUInt32LE(((e.mode ?? 0o100644) << 16) >>> 0, 38); ch.writeUInt32LE(offset, 42)
    central.push(ch, name)
    offset += 30 + name.length + data.length
  }
  const cd = Buffer.concat(central)
  const end = Buffer.alloc(22)
  end.writeUInt32LE(0x06054b50, 0); end.writeUInt16LE(entries.length, 8); end.writeUInt16LE(entries.length, 10)
  end.writeUInt32LE(cd.length, 12); end.writeUInt32LE(offset, 16)
  return Buffer.concat([...locals, cd, end])
}

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-panel-fn-${stamp}`)
  p = await panelSession(srv)
  anon = createClient(proj.url, proj.anonKey, opts)
  const t = await srv.admin.request('POST', '/tokens', { name: `e2e-panel-fn-${stamp}` })
  token = t.json.token
})

after(async () => {
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv) {
    await srv.admin.request('GET', '/tokens').then(async (r) => {
      for (const tk of r.json?.tokens ?? []) if (tk.name === `e2e-panel-fn-${stamp}`) await srv.admin.request('DELETE', `/tokens/${tk.id}`)
    }).catch(() => {})
    await srv.stop()
  }
})

test('no functions yet: the list offers to deploy, the guide shows the CLI command', async () => {
  const r = await p.html(base())
  assert.equal(r.status, 200)
  const t = text(r.text)
  assert.match(t, /Deploy your first function/)
  assert.match(t, /Deploy a new function/)
  const g = await p.html(`${base()}/new`)
  assert.equal(g.status, 200)
  assert.match(text(g.text), new RegExp(`kilerstack functions deploy ${proj.ref} \\./supabase/functions`))
  assert.match(g.text, /id="fn-drop"/)
  assert.match(g.text, /accept="[^"]*\.zip/)
  const unauth = await fetch(srv.origin + base(), { redirect: 'manual' })
  assert.equal(unauth.status, 303)
})

test('deploy by upload: tar.gz works, verify_jwt off is applied, bad archives are refused', async () => {
  const r = await deploy(pack(FIXTURES), '1')
  assert.equal(r.status, 200, r.text)
  const out = JSON.parse(r.text)
  assert.deepEqual(out.deployed.sort(), ['crash', 'echo', 'hello', 'hog', 'open', 'secret', 'selfcall', 'slow'])
  const l = await admin('GET', '')
  assert.equal(l.json.functions.find((f) => f.slug === 'hello').verify_jwt, true)
  // without the CSRF token the upload is refused
  const noCsrf = await p.html(`${base()}/_deploy`, { method: 'POST', headers: { origin: srv.origin, 'content-type': 'application/octet-stream' }, body: pack(FIXTURES) })
  assert.equal(noCsrf.status, 403)
  const notArchive = await deploy(Buffer.from('this is not an archive'))
  assert.equal(notArchive.status, 400)
  assert.match(JSON.parse(notArchive.text).message, /gzip|archive|tar/i)
  const empty = await deploy(Buffer.alloc(0))
  assert.equal(empty.status, 400)
  // a zip with one function and verify_jwt off
  const zip = zipOf([
    { name: 'pub-zip/', mode: 0o040755 },
    { name: 'pub-zip/index.ts', data: "Deno.serve(() => new Response(JSON.stringify({ zip: true }), { headers: { 'Content-Type': 'application/json' } }))" },
  ])
  const z = await deploy(zip, '0')
  assert.equal(z.status, 200, z.text)
  assert.deepEqual(JSON.parse(z.text).deployed, ['pub-zip'])
  assert.equal(JSON.parse(z.text).verify_jwt, false)
  assert.equal((await admin('GET', '')).json.functions.find((f) => f.slug === 'pub-zip').verify_jwt, false)
  const call = await fetch(`${proj.url}/functions/v1/pub-zip`)
  assert.equal(call.status, 200)
  assert.deepEqual(await call.json(), { zip: true })
})

test('zip archives get the same safety checks as tar.gz', async () => {
  const link = await deploy(zipOf([{ name: 'evil/index.ts', data: 'x' }, { name: 'evil/link', data: '/etc/passwd', mode: 0o120777 }]))
  assert.equal(link.status, 400)
  assert.match(JSON.parse(link.text).message, /link/)
  const traversal = await deploy(zipOf([{ name: '../outside/index.ts', data: 'x' }]))
  assert.equal(traversal.status, 400)
  const bad = await deploy(zipOf([{ name: '9bad name/index.ts', data: 'x' }]))
  assert.equal(bad.status, 400)
  const l = await admin('GET', '')
  assert.ok(!l.json.functions.some((f) => ['evil', 'outside'].includes(f.slug)))
  // the admin API takes a zip too (CLI and scripts)
  const viaApi = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/functions?only=zipped`, {
    method: 'POST', headers: { authorization: `Bearer ${token}` },
    body: zipOf([{ name: 'zipped/index.ts', data: 'Deno.serve(() => new Response("zipped"))' }]),
  })
  assert.equal(viaApi.status, 200)
  await admin('DELETE', '/zipped')
})

test('list: URL with copy button, verify_jwt state, search, sort, count', async () => {
  const r = await p.html(base())
  const t = text(r.text)
  assert.match(t, /Viewing 9 functions in total/)
  assert.match(t, /Sorted by name/)
  assert.ok(r.text.includes(`data-copy-text="http://${proj.ref}.gb.test/functions/v1/hello"`))
  assert.match(r.text, /verify_jwt is on for hello/)
  assert.match(r.text, /verify_jwt is off for pub-zip/)
  const s = await p.hx(`${base()}?q=hel`, 'GET', undefined, { 'hx-target': 'fn-table' })
  assert.doesNotMatch(s.text, /<html/)
  assert.match(s.text, />hello</)
  assert.doesNotMatch(s.text, />echo</)
  const none = await p.hx(`${base()}?q=zzz`, 'GET', undefined, { 'hx-target': 'fn-table' })
  assert.match(text(none.text), /No function name contains "zzz"/)
  const upd = await p.html(`${base()}?sort=updated`)
  assert.match(text(upd.text), /Sorted by last update/)
})

test('verify_jwt: the list button turns it on and off (off asks first), the Settings card needs a second Save', async () => {
  const dlg = await p.hx(`${fn('open')}/_jwt-off`)
  assert.match(text(dlg.text), /Turn off verify_jwt for open\?/)
  const on = await p.hx(`${fn('open')}/verify-jwt`, 'POST', { value: 'on' })
  assert.equal(on.status, 200)
  assert.equal((await admin('GET', '')).json.functions.find((f) => f.slug === 'open').verify_jwt, true)
  assert.equal((await fetch(`${proj.url}/functions/v1/open`)).status, 401)
  const off = await p.hx(`${fn('open')}/verify-jwt`, 'POST', { value: 'off', ack: '1' })
  assert.equal(off.status, 200)
  assert.equal((await fetch(`${proj.url}/functions/v1/open`)).status, 200)

  // Settings card: turning it off the first time only warns
  const warn = await p.hx(`${fn('echo')}/settings`, 'POST', {})
  assert.equal(warn.status, 200)
  assert.match(text(warn.text), /Anyone on the internet can call this function without a token/)
  assert.match(warn.text, /name="ack" value="1"/)
  assert.equal((await admin('GET', '')).json.functions.find((f) => f.slug === 'echo').verify_jwt, true)
  const saved = await p.hx(`${fn('echo')}/settings`, 'POST', { ack: '1' })
  assert.equal(saved.status, 200)
  assert.match(saved.headers.get('hx-trigger'), /verify_jwt is off for echo/)
  assert.equal((await admin('GET', '')).json.functions.find((f) => f.slug === 'echo').verify_jwt, false)
  assert.equal((await fetch(`${proj.url}/functions/v1/echo`)).status, 200)
  const back = await p.hx(`${fn('echo')}/settings`, 'POST', { verify_jwt: '1' })
  assert.equal(back.status, 200)
  assert.equal((await admin('GET', '')).json.functions.find((f) => f.slug === 'echo').verify_jwt, true)
  assert.equal((await fetch(`${proj.url}/functions/v1/echo`)).status, 401)
  const unknown = await p.hx(`${fn('nope')}/settings`, 'POST', {})
  assert.equal(unknown.status, 404)
})

test('Overview: counters follow real calls (2xx, 4xx), time ranges, charts are drawn', async () => {
  const empty = await p.html(fn('selfcall'))
  assert.match(text(empty.text), /No data to show/)
  assert.match(text(empty.text), /0 invocations in the last 24 hours and no errors/)
  for (let i = 0; i < 3; i++) {
    const { error } = await anon.functions.invoke('hello', { body: { name: `n${i}` } })
    assert.ifError(error)
  }
  const unauth = await fetch(`${proj.url}/functions/v1/hello`)
  assert.equal(unauth.status, 401)
  const m = await admin('GET', '/hello/metrics?range=1h')
  assert.equal(m.status, 200)
  assert.equal(m.json.calls, 4)
  assert.equal(m.json.c4xx, 1)
  assert.equal(m.json.c5xx, 0)
  assert.ok(m.json.max_ms >= m.json.avg_ms)
  assert.equal(m.json.points.length, 60)
  assert.equal(m.json.points.reduce((a, b) => a + b.calls, 0), 4)
  const page = await p.html(fn('hello'))
  const t = text(page.text)
  assert.match(t, /Total invocations 4/)
  assert.match(t, /4xx rate 25\.0%/)
  assert.match(t, /5xx rate 0%/)
  assert.match(t, /4 invocations in the last 24 hours: 0 server errors \(5xx\) and 1 client errors \(4xx\)/)
  assert.match(page.text, /<svg class="fn-chart"/)
  assert.match(page.text, /<rect class="b-warn"/)
  assert.match(page.text, /<rect class="b-ok"/)
  assert.match(page.text, /class="fn-ranges"/)
  for (const r of ['15m', '3h', '1d']) {
    const x = await p.hx(`${fn('hello')}?range=${r}`, 'GET', undefined, { 'hx-target': 'fn-overview' })
    assert.equal(x.status, 200)
    assert.doesNotMatch(x.text, /<html/)
    assert.match(text(x.text), /Total invocations 4/)
  }
  assert.equal((await admin('GET', '/hello/metrics?range=15m')).json.points.length, 15)
  assert.equal((await admin('GET', '/hello/metrics?range=1d')).json.points.length, 60)
  assert.equal((await admin('GET', '/nope/metrics')).status, 404)
  const noAuth = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/functions/hello/metrics`)
  assert.equal(noAuth.status, 401)
  assert.match(text(page.text), /CPU time and memory use are not reported/)
})

test('Logs: requests of this function are listed, filters work, live polls', async () => {
  const page = await p.html(`${fn('hello')}/logs`)
  assert.equal(page.status, 200)
  const t = text(page.text)
  assert.match(t, /Requests/)
  assert.match(t, /Runtime output/)
  assert.match(page.text, /<td class="mono">POST<\/td>/)
  assert.match(page.text, /<span class="badge ok">200<\/span>/)
  assert.match(page.text, /<span class="badge warn">401<\/span>/)
  const errs = await p.hx(`${fn('hello')}/logs?level=error`, 'GET', undefined, { 'hx-target': 'fn-logs-body' })
  assert.doesNotMatch(errs.text, /<html/)
  assert.match(errs.text, /badge warn">401/)
  assert.doesNotMatch(errs.text, /badge ok">200/)
  const q = await p.hx(`${fn('hello')}/logs?q=zzz-no-match`, 'GET', undefined, { 'hx-target': 'fn-logs-body' })
  assert.match(text(q.text), /No results found/)
  const live = await p.hx(`${fn('hello')}/logs?live=1`, 'GET', undefined, { 'hx-target': 'fn-logs-body' })
  assert.match(live.text, /hx-trigger="every 3s"/)
  assert.match(live.text, /data-poll/)
  const rt = await p.html(`${base()}/logs`)
  assert.equal(rt.status, 200)
  assert.match(text(rt.text), /Output of the edge runtime/)
  const rtFrag = await p.hx(`${base()}/_logs?live=1&q=worker`)
  assert.equal(rtFrag.status, 200)
})

test('Code: read-only tree and viewer, escaped, no path escape; download as tar.gz and zip', async () => {
  const page = await p.html(`${fn('hello')}/code`)
  assert.equal(page.status, 200)
  const t = text(page.text)
  assert.match(t, /hello\/index\.ts/)
  assert.match(t, /_shared\//)
  assert.match(t, /read only/)
  assert.match(page.text, /<ol class="fn-lines"/)
  assert.match(page.text, /Deno\.serve/)
  const shared = await p.hx(`${fn('hello')}/code?file=${encodeURIComponent('_shared/cors.ts')}`, 'GET', undefined, { 'hx-target': 'fn-code' })
  assert.doesNotMatch(shared.text, /<html/)
  assert.match(shared.text, /corsHeaders/)
  // other functions' files and paths that climb out are not served
  for (const f of ['../../.admin_password', '/etc/passwd', 'echo/index.ts', 'hello/../echo/index.ts', '.env']) {
    const r = await admin('GET', `/hello/file?path=${encodeURIComponent(f)}`)
    assert.equal(r.status, 400, f)
    const view = await p.html(`${fn('hello')}/code?file=${encodeURIComponent(f)}`)
    assert.equal(view.status, 200)
    assert.doesNotMatch(view.text, /root:|ADMIN/)
  }
  // a symlink in the source dir is never followed or listed
  const dir = path.join(DATA_DIR, 'functions', proj.ref, 'hello')
  fs.symlinkSync('/etc/hosts', path.join(dir, 'link.txt'))
  const files = await admin('GET', '/hello/files')
  assert.ok(!files.json.files.some((f) => f.path.endsWith('link.txt')))
  assert.equal((await admin('GET', '/hello/file?path=hello/link.txt')).status, 404)
  fs.rmSync(path.join(dir, 'link.txt'))
  // download
  const tgz = await p.html(`${fn('hello')}/_download?format=tar.gz`)
  assert.equal(tgz.status, 200)
  assert.match(tgz.headers.get('content-disposition'), /hello\.tar\.gz/)
  const names = execFileSync('tar', ['-tzf', '-'], { input: tgz.buf, encoding: 'utf8' }).split('\n')
  assert.ok(names.includes('hello/index.ts'), names.join(','))
  assert.ok(names.includes('_shared/cors.ts'))
  assert.ok(!names.some((n) => n.startsWith('echo/')))
  const zip = await p.html(`${fn('hello')}/_download?format=zip`)
  assert.equal(zip.buf.subarray(0, 2).toString(), 'PK')
  assert.ok(zip.buf.includes(Buffer.from('hello/index.ts')))
  // the download deploys again (round trip)
  const again = await deploy(tgz.buf, '1')
  assert.equal(again.status, 200, again.text)
  assert.ok(JSON.parse(again.text).deployed.includes('hello'))
  assert.equal((await admin('GET', '')).json.functions.find((f) => f.slug === 'hello').version, 2)
})

test('Settings: invoke examples (cURL, JavaScript, Python), key hidden until asked, develop locally, delete', async () => {
  const page = await p.html(`${fn('hello')}/settings`)
  assert.equal(page.status, 200)
  let t = text(page.text)
  assert.match(t, /Function configuration/)
  assert.match(t, /Verify JWT/)
  assert.match(t, /Invoke function/)
  assert.match(t, /Develop locally/)
  assert.match(t, /Delete function/)
  assert.match(page.text, /curl -i --request POST/)
  assert.ok(!page.text.includes(proj.anonKey), 'the anon key is not in the page by default')
  assert.match(page.text, /&lt;your-anon-key&gt;/)
  const js = await p.hx(`${fn('hello')}/settings?lang=js`, 'GET', undefined, { 'hx-target': 'fn-invoke' })
  assert.match(js.text, /supabase\.functions\.invoke\(&#39;hello&#39;/)
  const py = await p.hx(`${fn('hello')}/settings?lang=python`, 'GET', undefined, { 'hx-target': 'fn-invoke' })
  assert.match(py.text, /create_client/)
  const shown = await p.hx(`${fn('hello')}/settings?reveal=1`, 'GET', undefined, { 'hx-target': 'fn-invoke' })
  assert.ok(shown.text.includes(proj.anonKey))
  assert.doesNotMatch(shown.text, new RegExp(proj.serviceKey.slice(-30)))
  assert.match(page.text, new RegExp(`kilerstack functions deploy ${proj.ref} \\./supabase/functions --only hello`))

  // delete asks for the name
  assert.equal((await deployZipOnly('to-delete')).status, 200)
  const dlg = await p.hx(`${fn('to-delete')}/_delete`)
  assert.match(text(dlg.text), /Delete function "to-delete"\?/)
  const wrong = await p.hx(`${fn('to-delete')}/delete`, 'POST', { confirm: 'nope' })
  assert.equal(wrong.status, 422)
  assert.ok((await admin('GET', '')).json.functions.some((f) => f.slug === 'to-delete'))
  const del = await p.hx(`${fn('to-delete')}/delete`, 'POST', { confirm: 'to-delete' })
  assert.equal(del.status, 204)
  assert.equal(del.headers.get('hx-redirect'), base())
  assert.ok(!(await admin('GET', '')).json.functions.some((f) => f.slug === 'to-delete'))
  assert.equal((await p.html(fn('to-delete'))).status, 404)
  assert.equal((await fetch(`${proj.url}/functions/v1/to-delete`)).status, 404)
})

async function deployZipOnly(slug) {
  return deploy(zipOf([{ name: `${slug}/index.ts`, data: 'Deno.serve(() => new Response("ok"))' }]), '1')
}

test('Test panel: sheet opens from the URL, every Authorization choice works, answer shows status, time and body', async () => {
  const sheet = await p.hx(`${fn('hello')}?new=test`, 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.equal(sheet.status, 200)
  const t = text(sheet.text)
  for (const s of ['Test hello', 'HTTP method', 'Request body', 'Headers', 'Query parameters', 'Send Request', 'Send your first test request']) assert.ok(t.includes(s), s)
  const full = await p.html(`${fn('hello')}?new=test`)
  assert.match(full.text, /id="invoke-form"/)

  const send = (data) => p.hx(`${fn('hello')}/_invoke`, 'POST', { method: 'POST', body: '{"name":"Ada"}', hn: ['Content-Type'], hv: ['application/json'], ...data })
  const anonRes = await send({ auth: 'anon' })
  assert.equal(anonRes.status, 200)
  assert.match(anonRes.text, /class="badge ok">200 OK</)
  assert.match(anonRes.text, /hello Ada/)
  assert.match(text(anonRes.text), /\d+ ms/)
  const service = await send({ auth: 'service' })
  assert.match(service.text, /200 OK/)
  const none = await send({ auth: 'none' })
  assert.match(none.text, /class="badge warn">401 Unauthorized</)
  assert.match(none.text, /Missing authorization header/)
  const own = await send({ auth: 'none', hn: ['Authorization'], hv: [`Bearer ${proj.anonKey}`] })
  assert.match(own.text, /200 OK/)
  const user = await send({ auth: 'user', user_id: '11111111-1111-4111-8111-111111111111' })
  assert.match(user.text, /200 OK/)
  const noUid = await send({ auth: 'user', user_id: 'not-a-uuid' })
  assert.match(text(noUid.text), /Enter the user id/)

  // path, query and headers reach the function; the Authorization choice wins over a typed header
  const echo = await p.hx(`${fn('echo')}/_invoke`, 'POST', { method: 'PUT', auth: 'anon', path: '/a/b c', qn: ['x', 'y'], qv: ['1', 'two words'], body: 'raw text', hn: ['Content-Type', 'X-Custom', 'Authorization'], hv: ['text/plain', 'hi', 'Bearer attacker'] })
  assert.match(echo.text, /200 OK/)
  const body = JSON.parse(text(echo.text).match(/\{.*\}/)[0].replace(/\s/g, (m) => m))
  assert.equal(body.method, 'PUT')
  assert.equal(body.path, '/echo/a/b%20c')
  assert.equal(body.query, '?x=1&y=two+words')
  assert.equal(body.body, 'raw text')
  assert.equal(body.authorization, 'present')

  // 5xx and failures are reported, not hidden
  const crash = await p.hx(`${fn('crash')}/_invoke`, 'POST', { method: 'POST', auth: 'anon' })
  assert.match(crash.text, /class="badge danger">5\d\d/)

  // bad input is refused before any request goes out
  const dots = await send({ auth: 'anon', path: '/../echo' })
  assert.match(text(dots.text), /path is not valid/i)
  const qpath = await send({ auth: 'anon', path: '/x?y=1' })
  assert.match(text(qpath.text), /path is not valid/i)
  const badMethod = await send({ auth: 'anon', method: 'TRACE' })
  assert.match(text(badMethod.text), /Method must be/)
  const huge = await send({ auth: 'anon', body: 'x'.repeat(1100 * 1024) })
  assert.match(text(huge.text), /larger than 1 MB|did not complete/)
  const manyHeaders = await send({ auth: 'anon', hn: Array.from({ length: 31 }, (_, i) => `H${i}`), hv: Array.from({ length: 31 }, () => 'v') })
  assert.match(text(manyHeaders.text), /At most 30 headers/)
  const badHeader = await send({ auth: 'anon', hn: ['Bad Name'], hv: ['v'] })
  assert.match(text(badHeader.text), /not valid/)

  // the keys never appear in the answer
  for (const r of [anonRes, service, none, own, user, echo]) {
    assert.ok(!r.text.includes(proj.serviceKey) && !r.text.includes(proj.anonKey.slice(-25)))
  }
  const unknown = await p.hx(`${fn('nope')}/_invoke`, 'POST', { method: 'POST', auth: 'anon' })
  assert.match(text(unknown.text), /function not found/)
  const noCsrf = await p.html(`${fn('hello')}/_invoke`, { method: 'POST', headers: { origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded' }, body: 'method=POST&auth=service' })
  assert.equal(noCsrf.status, 403)
  const direct = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/functions/hello/invoke`, { method: 'POST', body: '{"auth":"service"}' })
  assert.equal(direct.status, 401)
})

test('Secrets: add rows and .env text, digest column, values never shown, reserved names, replace, delete', async () => {
  const page = await p.html(`${base()}/secrets`)
  assert.equal(page.status, 200)
  let t = text(page.text)
  assert.match(t, /Add or replace secrets/)
  assert.match(t, /No custom secrets created/)
  assert.match(t, /Default secrets/)
  assert.match(t, /SUPABASE_SERVICE_ROLE_KEY/)
  assert.match(page.text, /data-add-secret/)
  assert.match(page.text, /data-toggle-mask/)

  const long = 'line one\nline two with "quotes" and <b>tags</b>'
  const r = await p.hx(`${base()}/secrets`, 'POST', { sn: ['E2E_SECRET', 'MULTI_LINE', ''], sv: ['s3cret-value-123', long, ''] })
  assert.equal(r.status, 200, r.text)
  assert.match(r.headers.get('hx-trigger'), /refreshSecrets/)
  assert.match(r.headers.get('hx-trigger'), /Saved 2 secrets/)
  assert.match(r.text, /id="secret-form"/)
  assert.ok(!r.text.includes('s3cret-value-123'))
  const list = await p.hx(`${base()}/_secrets`)
  assert.ok(!list.text.includes('s3cret-value-123'), 'value is not in the list')
  assert.ok(!list.text.includes('quotes'))
  t = text(list.text)
  assert.match(t, /E2E_SECRET/)
  assert.ok(list.text.includes(sha12('s3cret-value-123')), 'digest of the value')
  assert.ok(list.text.includes(sha12(long)))
  assert.match(t, /SHA256/)
  assert.match(t, /(just now|1 minute ago)/)
  const meta = await admin('GET', '/secrets/meta')
  assert.deepEqual(meta.json.secrets.map((s) => s.name), ['E2E_SECRET', 'MULTI_LINE'])
  assert.equal(meta.json.secrets[0].digest, sha12('s3cret-value-123'))
  assert.ok(!JSON.stringify(meta.json).includes('s3cret-value-123'))
  assert.equal(meta.json.defaults.length, 4)
  assert.equal((await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/functions/secrets/meta`)).status, 401)

  // the function reads the value
  const out = await anon.functions.invoke('secret', { method: 'GET' })
  assert.ifError(out.error)
  assert.equal(out.data.value, 's3cret-value-123')

  // pasted .env text, comments and quotes
  const env = await p.hx(`${base()}/secrets`, 'POST', { sn: [''], sv: [''], env: '# comment\nENV_ONE=1\nexport ENV_TWO="two words"\nENV_THREE=\'x\'\n' })
  assert.equal(env.status, 200, env.text)
  assert.deepEqual((await admin('GET', '/secrets/meta')).json.secrets.map((s) => s.name), ['ENV_ONE', 'ENV_THREE', 'ENV_TWO', 'E2E_SECRET', 'MULTI_LINE'].sort())
  assert.equal((await admin('GET', '/secrets/meta')).json.secrets.find((s) => s.name === 'ENV_TWO').digest, sha12('two words'))

  // replace keeps the name, changes the digest
  const form = await p.hx(`${base()}/_secret-form?name=E2E_SECRET`)
  assert.match(form.text, /name="sn" value="E2E_SECRET"[^>]*readonly/)
  assert.ok(!form.text.includes('s3cret-value-123'))
  assert.equal((await p.hx(`${base()}/secrets`, 'POST', { sn: ['E2E_SECRET'], sv: ['new-value'] })).status, 200)
  assert.equal((await admin('GET', '/secrets/meta')).json.secrets.find((s) => s.name === 'E2E_SECRET').digest, sha12('new-value'))

  // validation
  const reserved = await p.hx(`${base()}/secrets`, 'POST', { sn: ['SUPABASE_URL'], sv: ['x'] })
  assert.equal(reserved.status, 422)
  assert.match(text(reserved.text), /Reserved name/)
  const lower = await p.hx(`${base()}/secrets`, 'POST', { sn: ['bad-name'], sv: ['x'] })
  assert.equal(lower.status, 422)
  assert.match(text(lower.text), /Use A-Z, 0-9 and _/)
  const noVal = await p.hx(`${base()}/secrets`, 'POST', { sn: ['NO_VALUE'], sv: [''] })
  assert.equal(noVal.status, 422)
  assert.match(text(noVal.text), /Enter a value for NO_VALUE/)
  const nothing = await p.hx(`${base()}/secrets`, 'POST', { sn: [''], sv: [''] })
  assert.equal(nothing.status, 422)
  const badEnv = await p.hx(`${base()}/secrets`, 'POST', { sn: [''], sv: [''], env: 'just words' })
  assert.equal(badEnv.status, 422)
  assert.match(text(badEnv.text), /No KEY=value lines/)
  const resEnv = await p.hx(`${base()}/secrets`, 'POST', { sn: [''], sv: [''], env: 'SUPABASE_X=1' })
  assert.equal(resEnv.status, 422)
  const big = await p.hx(`${base()}/secrets`, 'POST', { sn: ['BIG'], sv: ['x'.repeat(40 * 1024)] })
  assert.equal(big.status, 422)
  assert.match(text(big.text), /larger than 32 KB/)
  assert.ok(!(await admin('GET', '/secrets/meta')).json.secrets.some((s) => ['NO_VALUE', 'BIG', 'bad-name'].includes(s.name)))
  assert.ok(!reserved.text.includes('value="x"'), 'a rejected value is not sent back')

  // a rejected save keeps the typed names, never the values
  const keep = await p.hx(`${base()}/secrets`, 'POST', { sn: ['KEEP_ME', 'bad'], sv: ['secret-typed', 'y'] })
  assert.equal(keep.status, 422)
  assert.match(keep.text, /name="sn" value="KEEP_ME"/)
  assert.ok(!keep.text.includes('secret-typed'))

  // delete
  const dlg = await p.hx(`${base()}/_secret-delete?name=ENV_ONE`)
  assert.match(text(dlg.text), /Delete secret ENV_ONE\?/)
  const del = await p.hx(`${base()}/secrets/delete`, 'POST', { name: 'ENV_ONE' })
  assert.equal(del.status, 204)
  assert.match(del.headers.get('hx-trigger'), /refreshSecrets/)
  assert.ok(!(await admin('GET', '/secrets/meta')).json.secrets.some((s) => s.name === 'ENV_ONE'))
  const noCsrf = await p.html(`${base()}/secrets/delete`, { method: 'POST', headers: { origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded' }, body: 'name=E2E_SECRET' })
  assert.equal(noCsrf.status, 403)
  // a secret name with markup is shown escaped
  const html = await p.hx(`${base()}/_secret-delete?name=${encodeURIComponent('"><script>alert(1)</script>')}`)
  assert.doesNotMatch(html.text, /<script>alert/)
})

test('a deleted function drops its counters; the list and detail show 404 for unknown names', async () => {
  assert.equal((await p.html(fn('does-not-exist'))).status, 404)
  assert.equal((await p.html(`${fn('does-not-exist')}/code`)).status, 404)
  const m = await admin('GET', '/to-delete/metrics')
  assert.equal(m.status, 404)
})
