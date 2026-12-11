// The jobs catalog plugin (plugins/jobs) in a real project: the exports with
// parallel sessions (no double claim), retries with backoff and dead letters,
// the lease reaper, the cron worker that pushes to a function of the project
// and to a local mock (with the HMAC signature), and the rights of a plugin
// that requires jobs (e2e/fixtures/plugins/queue-client) and of one that does not.
//
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test plugin-jobs.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { execFile } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { BUILTIN, pluginContext, sqlAs, copyPlugin, mockServer, pluginLogin, findBlock, sleep } from './helpers/plugins.mjs'
import { DB_CONTAINER } from './helpers/env.mjs'

const ID = 'jobs'
const S = 'plugin_jobs'
const CLIENT = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'plugins', 'queue-client')
const SECRET = 'jobs-e2e-signing-secret'
const stamp = Date.now()
const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }
let srv, proj, ctx, mock, work

const q = (sql) => sqlAs(proj.ref, sql)
const api = (body, jwt) => ctx.fn(`${ID}-api`, { jwt: jwt ?? proj.serviceKey, body })
const ui = (body) => ctx.ui(ID, 'jobs', body)
const status = (id) => q(`select status || '|' || attempts || '|' || last_error from ${S}.jobs where id = ${id}`)

// psqlAsync runs SQL in its own session (a separate psql process).
function psqlAsync(sql, role) {
  return new Promise((resolve, reject) => {
    const p = execFile('docker', ['exec', '-i', DB_CONTAINER, 'psql', '-U', 'supabase_admin', '-d', `p_${proj.ref}`, '-v', 'ON_ERROR_STOP=1', '-qAt'],
      (err, stdout, stderr) => (err ? reject(new Error(stderr || err.message)) : resolve(stdout.trim())))
    p.stdin.end(`set role ${role};\n${sql};\n`)
  })
}

async function until(f, ms = 60000, what = 'condition') {
  const end = Date.now() + ms
  for (;;) {
    const v = f()
    if (v) return v
    if (Date.now() > end) throw new Error(`timed out waiting for ${what}`)
    await sleep(1000)
  }
}

before(async () => {
  work = fs.mkdtempSync(path.join(os.tmpdir(), 'e2e-jobs-'))
  srv = await startServer()
  proj = await createProject(srv, `e2e-jobs-${stamp}`)
  ctx = await pluginContext(srv, proj)
  mock = await mockServer(({ headers, body }) => {
    const [t, v1] = String(headers['x-jobs-signature'] ?? '').split(',').map((p) => p.split('=')[1])
    const want = crypto.createHmac('sha256', SECRET).update(`${t}.${body}`).digest('hex')
    if (v1 !== want) return { status: 401, text: 'bad signature' }
    return JSON.parse(body).payload?.fail ? { status: 503, text: 'mock says no' } : { text: 'ok' }
  })
})

after(async () => {
  await mock?.close()
  await ctx?.close()
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  await srv?.stop()
  if (work) fs.rmSync(work, { recursive: true, force: true })
})

test('the catalog package (dry run); a copy whose net: list names the mock is installed', b, async () => {
  const dry = await ctx.api('POST', '/install-from-catalog?dry_run=true', { id: ID })
  assert.equal(dry.status, 200, dry.text)
  assert.deepEqual(dry.json.permissions, ['cron'])
  assert.deepEqual(dry.json.cron, ['plugin:jobs:worker (10 seconds) -> jobs-worker', 'plugin:jobs:reap (* * * * *)', 'plugin:jobs:retention (40 3 * * *)'])
  assert.equal(dry.json.exports.length, 5)
  const dir = copyPlugin(work, ID, (m) => m.replace('  - cron\n', `  - cron\n  - net:${mock.host}\n`))
  const r = await ctx.installDir(dir)
  assert.equal(r.status, 'installed', 'the signing secret is optional')
  assert.equal((await ctx.health(ID)).healthy, true)
})

test('api: service_role only, input checks', b, async () => {
  const user = await ctx.signUp()
  assert.equal((await api({ action: 'enqueue', queue: 'x' }, user.jwt)).status, 403)
  for (const [body, msg] of [[{ action: 'enqueue', queue: 'Bad Name' }, /queue must match/], [{ action: 'enqueue', queue: 'a', max_attempts: 0 }, /max_attempts/],
    [{ action: 'enqueue', queue: 'a', run_at: 'soon' }, /run_at/], [{ action: 'enqueue', queue: 'a', payload: { x: 'y'.repeat(70000) } }, /64 KB/],
    [{ action: 'claim' }, /queue is required/], [{ action: 'complete', id: 'x' }, /id must be/], [{ action: 'nope' }, /action must be/],
    [{ action: 'set_queue', name: 'a', target: 'ftp://x' }, /out of range/], [{ action: 'set_queue', name: 'a', timeout_seconds: 61 }, /timeout_seconds/]]) {
    const r = await api(body)
    assert.equal(r.status, 400, `${JSON.stringify(body).slice(0, 80)}: ${r.text}`)
    assert.match(r.json.error, msg)
  }
  assert.equal(q(`select count(*) from ${S}.jobs`), '0')
})

test('pull: parallel sessions never claim the same job (FOR UPDATE SKIP LOCKED)', b, async () => {
  for (let i = 0; i < 6; i++) assert.equal((await api({ action: 'enqueue', queue: 'pull', payload: { i } })).status, 200)
  // Each session claims one job and holds its lock for a moment.
  const outs = await Promise.all(Array.from({ length: 12 }, () =>
    psqlAsync(`begin; select id from ${S}.claim('pull', 1, 60); select pg_sleep(0.6); commit`, 'service_role')))
  const ids = outs.flatMap((o) => o.split('\n').filter((l) => /^\d+$/.test(l)))
  assert.equal(ids.length, 6, outs.join(' / '))
  assert.equal(new Set(ids).size, 6, 'no job twice')
  assert.equal(q(`select count(*) from ${S}.jobs where queue = 'pull' and status = 'running' and attempts = 1`), '6')
  // The api claims nothing more: all are running.
  assert.deepEqual((await api({ action: 'claim', queue: 'pull', limit: 10 })).json.jobs, [])
})

test('complete, fail with backoff, dead after max attempts; end users cannot claim or finish', b, async () => {
  const [a, c] = q(`select string_agg(id::text, ',' order by id) from ${S}.jobs where queue = 'pull'`).split(',')
  assert.equal((await api({ action: 'complete', id: Number(a) })).json.ok, true)
  assert.equal((await api({ action: 'complete', id: Number(a) })).json.ok, false, 'not running any more')
  assert.equal(status(a), 'done|1|')
  q(`update ${S}.jobs set max_attempts = 2, backoff_seconds = 30 where id = ${c}`)
  assert.equal((await api({ action: 'fail', id: Number(c), error: 'first' })).json.status, 'queued')
  const wait = Number(q(`select round(extract(epoch from run_at - now())) from ${S}.jobs where id = ${c}`))
  assert.ok(wait > 20 && wait <= 30, `backoff ${wait}`)
  assert.deepEqual((await api({ action: 'claim', queue: 'pull' })).json.jobs, [], 'not due yet')
  q(`update ${S}.jobs set run_at = now() where id = ${c}`)
  const got = (await api({ action: 'claim', queue: 'pull' })).json.jobs
  assert.deepEqual(got.map((j) => [j.id, j.attempts, j.max_attempts]), [[Number(c), 2, 2]])
  assert.equal(sqlAs(proj.ref, `select ${S}.fail(${c}, 'second')`, 'service_role'), 'dead')
  assert.equal(status(c), 'dead|2|second')
  // A user's app request (JWT claims with role authenticated) may enqueue, not claim or finish.
  const asUser = (sql) => sqlAs(proj.ref, `set request.jwt.claims = '{"role": "authenticated", "sub": "${crypto.randomUUID()}"}'; ${sql}`, 'authenticated')
  assert.match(asUser(`select ${S}.enqueue('pull', '{"from": "user"}')`), /^\d+$/)
  assert.throws(() => asUser(`select * from ${S}.claim('pull', 1, 10)`), /only server code/)
  assert.throws(() => asUser(`select ${S}.complete(${a})`), /only server code/)
  assert.throws(() => asUser(`select count(*) from ${S}.jobs`), /permission denied/)
})

test('reap: a lease that ran out counts as a failed run', b, async () => {
  const id = (await api({ action: 'enqueue', queue: 'lease', max_attempts: 3 })).json.id
  const got = (await api({ action: 'claim', queue: 'lease', lease_seconds: 1 })).json.jobs
  assert.equal(got[0].id, id)
  await sleep(1500)
  assert.ok(Number(sqlAs(proj.ref, `select ${S}.reap()`, pluginLogin(proj.ref, ID))) >= 1)
  assert.match(status(id), /^queued\|1\|the lease ran out/)
  // A paused queue gives nothing.
  q(`update ${S}.jobs set run_at = now() where id = ${id}`)
  assert.equal((await api({ action: 'set_queue', name: 'lease', paused: true })).json.queue.paused, true)
  assert.deepEqual((await api({ action: 'claim', queue: 'lease' })).json.jobs, [])
  await api({ action: 'set_queue', name: 'lease', paused: false })
  assert.equal((await api({ action: 'claim', queue: 'lease' })).json.jobs.length, 1)
})

test('a plugin that requires jobs gets its exports and nothing else; jobs cannot go while it is installed', b, async () => {
  const r = await ctx.installDir(CLIENT)
  assert.equal(r.status, 'installed')
  assert.deepEqual(r.uses, ['uses:jobs'])
  let p = await ctx.fn('queue-client-probe', { jwt: proj.serviceKey, body: { queue: 'from-plugin', payload: { a: 1 } } })
  assert.equal(p.status, 200, p.text)
  assert.match(p.json.enqueue, /^ok \{"id":"?\d+"?\}$/)
  assert.deepEqual([p.json.read_table, p.json.internal_fn], ['error 42501', 'error 42501'])
  assert.equal(q(`select count(*) from ${S}.jobs where queue = 'from-plugin'`), '1')
  const un = await ctx.api('DELETE', `/${ID}`)
  assert.equal(un.status, 409, un.text)
  assert.match(un.json.message, /required by queue-client/)
  // Disabling jobs takes the right away; enabling gives it back.
  assert.equal((await ctx.api('POST', `/${ID}/disable`)).status, 200)
  p = await ctx.fn('queue-client-probe', { jwt: proj.serviceKey, body: { queue: 'from-plugin', payload: {} } })
  assert.equal(p.json.enqueue, 'error 42501')
  assert.equal((await ctx.api('POST', `/${ID}/enable`)).status, 200)
  // The same plugin without requires: no right at all.
  await ctx.uninstall('queue-client')
  const bare = fs.mkdtempSync(path.join(work, 'client-'))
  fs.cpSync(CLIENT, bare, { recursive: true })
  const mf = path.join(bare, 'kilerstack-plugin.yaml')
  fs.writeFileSync(mf, fs.readFileSync(mf, 'utf8').replace(/requires:\n.*\n/, ''))
  await ctx.installDir(bare)
  p = await ctx.fn('queue-client-probe', { jwt: proj.serviceKey, body: { queue: 'from-plugin', payload: {} } })
  assert.equal(p.json.enqueue, 'error 42501')
  await ctx.uninstall('queue-client')
  await ctx.installDir(CLIENT)
})

test('push: the worker waits for the signing secret, then sends to a function of the project with retries', b, async () => {
  assert.equal((await ctx.fn(`${ID}-worker`, { jwt: proj.serviceKey, body: {} })).status, 404, 'only cron calls it')
  await ctx.secrets('queue-client', { SIGNING_SECRET: SECRET }) // the receiver checks the signature with it
  // Start the receiver: the first requests to a cold function can fail in the runtime (the job would retry).
  assert.equal((await ctx.fn('queue-client-receive', { body: { unsigned: true } })).status, 401)
  assert.equal((await api({ action: 'set_queue', name: 'local', target: '/functions/v1/queue-client-receive', max_attempts: 2, backoff_seconds: 1 })).status, 200)
  const ok = (await api({ action: 'enqueue', queue: 'local', payload: { n: 1 } })).json.id
  const bad = (await api({ action: 'enqueue', queue: 'local', payload: { fail: true } })).json.id
  const warn = await ui({})
  assert.match(findBlock(warn.blocks, (x) => x.type === 'alert')?.text ?? '', /SIGNING_SECRET/)
  await until(() => q(`select count(*) from cron.job_run_details d join cron.job j using (jobid)
    where j.jobname = 'plugin:jobs:worker' and d.status = 'failed' and d.return_message like '%SIGNING_SECRET%'`) !== '0', 40000, 'a failed worker run')
  assert.equal(status(ok), 'queued|0|')
  await ctx.secrets(ID, { SIGNING_SECRET: SECRET })
  await until(() => status(ok).startsWith('done') && status(bad).startsWith('dead'), 90000, 'the pushed jobs')
  assert.equal(status(ok), 'done|1|')
  assert.equal(status(bad), 'dead|2|HTTP 500: asked to fail')
  assert.equal(q(`select string_agg(attempt::text, ',' order by id) from plugin_queue_client.received where job_id = ${bad}`), '1,2')
  assert.equal(q(`select payload::text from plugin_queue_client.received where job_id = ${ok}`), '{"n": 1}')
  assert.equal(findBlock((await ui({})).blocks, (x) => x.type === 'alert'), null, 'no warning once the secret is set')
})

test('push to an outside host: signed, no project key; a host off the net: list fails', b, async () => {
  await api({ action: 'set_queue', name: 'mock', target: `${mock.url}/hook`, max_attempts: 1 })
  await api({ action: 'set_queue', name: 'blocked', target: 'https://example.org/hook', max_attempts: 1 })
  const ok = (await api({ action: 'enqueue', queue: 'mock', payload: { hello: 'mock' } })).json.id
  const no = (await api({ action: 'enqueue', queue: 'mock', payload: { fail: true } })).json.id
  const blocked = (await api({ action: 'enqueue', queue: 'blocked', payload: {} })).json.id
  await until(() => !q(`select count(*) from ${S}.jobs where id in (${ok}, ${no}, ${blocked}) and status <> 'queued' and status <> 'running'`).startsWith('0') &&
    q(`select count(*) from ${S}.jobs where id in (${ok}, ${no}, ${blocked}) and status in ('queued', 'running')`) === '0', 60000, 'the mock jobs')
  assert.equal(status(ok), 'done|1|')
  assert.equal(status(no), 'dead|1|HTTP 503: mock says no')
  assert.match(status(blocked), /^dead\|1\|.*net access/i)
  const hit = mock.requests.find((r) => r.body.includes('"hello":"mock"'))
  assert.equal(hit.headers.apikey, undefined, 'the anon key goes only to functions of the project')
  assert.equal(JSON.parse(hit.body).attempt, 1)
})

test('ui page Jobs: stats, tabs, retry and cancel (row and bulk), details, queue form and in-place edits', b, async () => {
  let a = await ui({})
  const st = Object.fromEntries(findBlock(a.blocks, (x) => x.type === 'stats').items.map((i) => [i.label, i.value]))
  assert.equal(st.Dead, Number(q(`select count(*) from ${S}.jobs where status = 'dead'`)))
  a = await ui({ action: 'tab', state: a.state, values: { tab: 'dead' } })
  let t = findBlock(a.blocks, (x) => x.type === 'table' && x.id === 'jobs')
  assert.ok(t.rows.length >= 3 && t.rows.every((r) => r.status.text === 'dead'))
  assert.deepEqual(t.bulk_actions.map((x) => x.action), ['retry_many', 'cancel_many'])
  const dead = t.rows[0].id
  a = await ui({ action: 'detail', state: a.state, values: { id: dead } })
  assert.equal(findBlock(a.blocks, (x) => x.type === 'modal').blocks[0].value.id, dead)
  a = await ui({ action: 'retry', state: a.state, values: { id: dead } })
  assert.equal(a.toast.text, '1 job(s) will run now')
  assert.match(status(dead), /^(queued|running|done|dead)\|/)
  q(`update ${S}.queues set paused = true`)
  const ids = [1, 2, 3].map(() => Number(q(`select ${S}.enqueue('ui', '{}')`)))
  a = await ui({ action: 'cancel_many', state: a.state, values: { ids: ids.map(String) } })
  assert.equal(a.toast.text, 'Cancelled 3 job(s)')
  a = await ui({ action: 'cancel', values: { id: ids[0] } })
  assert.equal(a.toast.tone, 'warn')
  a = await ui({ action: 'retry_many', values: { ids: ids.map(String) } })
  assert.equal(a.toast.text, '3 job(s) will run now')
  // Queue form: field errors, then a save; in-place edits check their value.
  a = await ui({ action: 'save_queue', target: 'queue', values: { name: 'Bad', target: 'ftp://x', max_attempts: 99, backoff_seconds: 5, timeout_seconds: 5 } })
  assert.deepEqual(Object.keys(a.errors).sort(), ['max_attempts', 'name', 'target'])
  a = await ui({ action: 'save_queue', values: { name: 'reports', target: '', max_attempts: 3, backoff_seconds: 60, timeout_seconds: 10 } })
  assert.equal(a.toast.text, 'Saved queue reports')
  const qt = findBlock(a.blocks, (x) => x.type === 'table' && x.id === 'queues')
  assert.ok(qt.rows.some((r) => r.id === 'reports' && r.max_attempts === 3))
  assert.equal((await ui({ action: 'edit_queue', values: { id: 'reports', column: 'target', value: 'javascript:alert(1)' } })).toast.tone, 'danger')
  assert.equal((await ui({ action: 'edit_queue', values: { id: 'reports', column: 'max_attempts', value: 0 } })).toast.tone, 'danger')
  assert.equal((await ui({ action: 'edit_queue', values: { id: 'reports', column: 'paused', value: false } })).toast.text, 'Saved reports')
  assert.equal((await ui({ action: 'edit_queue', values: { id: 'reports', column: 'name', value: 'x' } })).toast.tone, 'danger')
  q(`update ${S}.queues set paused = false`)
  assert.equal((await ctx.fn(`${ID}-ui`, { jwt: proj.serviceKey, body: { ui: 1, page: 'jobs', action: null } })).status, 404)
})

test('retention, uninstall', b, async () => {
  q(`update ${S}.jobs set finished_at = now() - interval '8 days' where status = 'done';
     update ${S}.jobs set finished_at = now() - interval '10 days' where status = 'dead'`)
  const before = Number(q(`select count(*) from ${S}.jobs where status = 'done'`))
  assert.ok(before > 0)
  assert.equal(sqlAs(proj.ref, `select ${S}.prune()`, pluginLogin(proj.ref, ID)), String(before))
  assert.ok(Number(q(`select count(*) from ${S}.jobs where status = 'dead'`)) > 0, 'dead jobs stay 30 days')
  await ctx.uninstall('queue-client')
  await ctx.uninstall(ID)
  assert.equal(q(`select count(*) from cron.job where jobname like 'plugin:jobs:%'`), '0')
})
