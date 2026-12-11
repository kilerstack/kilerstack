// The llm-proxy catalog plugin (plugins/llm-proxy) in a real project, against
// a local mock of the Anthropic Messages API (the shipped manifest names only
// api.anthropic.com; the test installs a copy whose net: list names the mock).
// It checks the request the provider gets, input and size limits, the daily
// quotas (also with parallel calls), refunds, the usage log without text, and
// the panel page with quota edits and a test prompt.
//
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test plugin-llm-proxy.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { BUILTIN, pluginContext, sqlAs, copyPlugin, mockServer, pluginLogin, findBlock } from './helpers/plugins.mjs'

const ID = 'llm-proxy'
const S = 'plugin_llm_proxy'
const KEY = 'sk-ant-e2e-proxy-key-not-real'
const stamp = Date.now()
const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }
let srv, proj, ctx, mock, work, alice, bob

const q = (sql) => sqlAs(proj.ref, sql)
const chat = (u, body) => ctx.fn(`${ID}-chat`, { jwt: u.jwt, body })
const hello = (extra = {}) => ({ messages: [{ role: 'user', content: 'Hello there' }], ...extra })
const ui = (body) => ctx.ui(ID, 'usage', body)
const calls = () => mock.requests.filter((r) => r.url === '/v1/messages')
const today = (u) => q(`select coalesce((select requests || '/' || tokens from ${S}.daily where user_id = '${u.id}' and day = (now() at time zone 'UTC')::date), '0/0')`)

before(async () => {
  work = fs.mkdtempSync(path.join(os.tmpdir(), 'e2e-llm-'))
  srv = await startServer()
  proj = await createProject(srv, `e2e-llm-${stamp}`)
  ctx = await pluginContext(srv, proj)
  mock = await mockServer(({ url, headers, body }) => {
    if (url !== '/v1/messages') return { status: 404, json: { type: 'error', error: { type: 'not_found_error', message: 'no route' } } }
    if (headers['x-api-key'] !== KEY) return { status: 401, json: { type: 'error', error: { type: 'authentication_error', message: 'invalid x-api-key' } } }
    const req = JSON.parse(body)
    const text = JSON.stringify(req.messages)
    if (text.includes('FAIL500')) return { status: 500, json: { type: 'error', error: { type: 'api_error', message: 'Internal server error' } } }
    if (text.includes('BAD400')) return { status: 400, json: { type: 'error', error: { type: 'invalid_request_error', message: 'messages: bad' } } }
    return { json: {
      id: 'msg_mock_1', type: 'message', role: 'assistant', model: req.model,
      content: [{ type: 'thinking', thinking: 'secret reasoning', signature: 'sig' }, { type: 'text', text: `echo: ${req.messages.at(-1).content}` }],
      stop_reason: text.includes('REFUSE') ? 'refusal' : 'end_turn', usage: { input_tokens: 10, output_tokens: 5 },
    } }
  })
})

after(async () => {
  await mock?.close()
  await ctx?.close()
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  await srv?.stop()
  if (work) fs.rmSync(work, { recursive: true, force: true })
})

test('install a copy that may reach the mock; without the key a call answers 503 and costs nothing', b, async () => {
  const dry = await ctx.api('POST', '/install-from-catalog?dry_run=true', { id: ID })
  assert.equal(dry.status, 200, dry.text)
  assert.deepEqual(dry.json.permissions, ['net:api.anthropic.com', 'read:auth.users(email,id)', 'cron'])
  assert.deepEqual(dry.json.missing_secrets, ['API_KEY'])
  const dir = copyPlugin(work, ID, (m) => m.replace('  - cron\n', `  - cron\n  - net:${mock.host}\n`))
  assert.equal((await ctx.installDir(dir)).status, 'needs-setup')
  await ctx.settings(ID, { base_url: mock.url })
  alice = await ctx.signUp()
  bob = await ctx.signUp()
  const r = await chat(alice, hello())
  assert.equal(r.status, 503, r.text)
  assert.match(r.json.error, /API_KEY is not set/)
  assert.equal(today(alice), '0/0', 'the request was given back')
  assert.equal((await ctx.secrets(ID, { API_KEY: KEY })).status, 'installed')
})

test('a call: the provider gets the key, the version, the fields; the app gets text and usage, never thinking', b, async () => {
  const before = calls().length
  const r = await chat(alice, hello({ system: 'Be brief.', max_tokens: 100 }))
  assert.equal(r.status, 200, r.text)
  assert.deepEqual(r.json, {
    id: 'msg_mock_1', model: 'claude-opus-5-5', content: [{ type: 'thinking' }, { type: 'text', text: 'echo: Hello there' }], stop_reason: 'end_turn',
    usage: { input_tokens: 10, output_tokens: 5 }, quota: { requests_left: 49, tokens_left: 49985 },
  })
  assert.equal(calls().length - before, 1)
  const c = calls().at(-1)
  assert.equal(c.headers['x-api-key'], KEY)
  assert.equal(c.headers['anthropic-version'], '2023-06-01')
  assert.equal(c.headers['anthropic-beta'], 'server-side-fallback-2026-07-01')
  assert.deepEqual(JSON.parse(c.body), { model: 'claude-opus-5-5', max_tokens: 100, messages: [{ role: 'user', content: 'Hello there' }],
    system: 'Be brief.', fallbacks: 'default' })
  assert.equal(today(alice), '1/15')
  // Haiku takes no fallbacks; the setting turns them off for every model.
  assert.equal((await chat(alice, hello({ model: 'claude-haiku-5-5' }))).status, 200)
  let body = JSON.parse(calls().at(-1).body)
  assert.deepEqual([body.fallbacks, body.max_tokens, calls().at(-1).headers['anthropic-beta']], [undefined, 4096, undefined])
  await ctx.settings(ID, { refusal_fallback: false })
  assert.equal((await chat(alice, hello())).status, 200)
  assert.equal(JSON.parse(calls().at(-1).body).fallbacks, undefined)
  await ctx.settings(ID, { refusal_fallback: null })
  // A refusal passes through as stop_reason and is logged.
  const rf = await chat(alice, { messages: [{ role: 'user', content: [{ type: 'text', text: 'REFUSE this' }] }] })
  assert.equal(rf.json.stop_reason, 'refusal')
  assert.equal(q(`select status from ${S}.usage order by id desc limit 1`), 'refused')
  // The log has no text and no key; neither has the runtime log.
  assert.equal(q(`select count(*) from information_schema.columns where table_schema = '${S}' and column_name ~ '(prompt|content|text|message)'`), '0')
  const logs = await srv.admin.request('GET', `/projects/${proj.ref}/functions/logs?tail=2000`)
  assert.doesNotMatch(logs.json.logs, new RegExp(KEY), 'the key is never logged')
})

test('input checks and the body limit', b, async () => {
  assert.equal((await ctx.fn(`${ID}-chat`, { body: hello() })).status, 401, 'anon key')
  for (const [body, msg] of [[{}, /messages must be a list/], [{ messages: [] }, /messages must be a list/],
    [{ messages: [{ role: 'system', content: 'x' }] }, /role must be user or assistant/], [{ messages: [{ role: 'user', content: '' }] }, /content must be/],
    [{ messages: [{ role: 'user', content: [{ type: 'image', source: {} }] }] }, /content must be/],
    [{ messages: [{ role: 'user', content: [{ type: 'text', text: 'x', cache_control: {} }] }] }, /content must be/],
    [{ messages: [{ role: 'assistant', content: 'x' }] }, /first message must be from the user/],
    [hello({ model: 'gpt-5' }), /model must be one of claude-opus-5-5, claude-sonnet-5-5, claude-haiku-5-5/],
    [hello({ max_tokens: 4097 }), /max_tokens must be 1-4096/], [hello({ system: 7 }), /system must be text/], [[1], /JSON object/]]) {
    const r = await chat(alice, body)
    assert.equal(r.status, 400, `${JSON.stringify(body).slice(0, 80)}: ${r.text}`)
    assert.match(r.json.error, msg)
  }
  assert.equal((await chat(alice, hello({ system: 'x'.repeat(33 * 1024) }))).status, 413)
  assert.equal(today(alice), '4/60', 'refused input costs nothing')
})

test('provider errors: 502 and the request back when it failed; 400 passed on', b, async () => {
  let r = await chat(bob, { messages: [{ role: 'user', content: 'FAIL500' }] })
  assert.equal(r.status, 502)
  assert.match(r.json.error, /the provider answered 500: Internal server error/)
  assert.equal(today(bob), '0/0')
  r = await chat(bob, { messages: [{ role: 'user', content: 'BAD400' }] })
  assert.equal(r.status, 400)
  assert.equal(today(bob), '1/0')
  assert.equal(q(`select string_agg(status, ',' order by id) from ${S}.usage where user_id = '${bob.id}'`), 'error,error')
})

test('quotas: requests (also in parallel), tokens, an own quota, 0 blocks', b, async () => {
  await ctx.settings(ID, { requests_per_day: 3 })
  const carol = await ctx.signUp()
  const res = await Promise.all(Array.from({ length: 6 }, () => chat(carol, hello())))
  assert.deepEqual(res.map((r) => r.status).sort(), [200, 200, 200, 429, 429, 429])
  const over = res.find((r) => r.status === 429).json
  assert.match(over.error, /daily quota is used up/)
  assert.deepEqual([over.quota.requests, over.quota.requests_per_day], [3, 3])
  assert.equal(today(carol), '3/45')
  assert.equal(q(`select count(*) from ${S}.usage where user_id = '${carol.id}' and status = 'quota'`), '3')
  await ctx.settings(ID, { requests_per_day: 100, tokens_per_day: 20 })
  const dave = await ctx.signUp()
  assert.equal((await chat(dave, hello())).json.quota.tokens_left, 5)
  assert.equal((await chat(dave, hello())).status, 200, '15 < 20: checked before the call')
  assert.equal((await chat(dave, hello())).status, 429, '30 >= 20')
  q(`insert into ${S}.quotas (user_id, requests_per_day, tokens_per_day) values ('${dave.id}', 10, 1000)`)
  assert.equal((await chat(dave, hello())).status, 200, 'an own quota wins over the settings')
  q(`update ${S}.quotas set requests_per_day = 0 where user_id = '${dave.id}'`)
  assert.equal((await chat(dave, hello())).status, 429, '0 blocks')
  await ctx.settings(ID, { requests_per_day: null, tokens_per_day: null })
})

test('ui page LLM usage: stats, chart, users, quota edits with field errors, reset, test prompt', b, async () => {
  let a = await ui({})
  const st = Object.fromEntries(findBlock(a.blocks, (x) => x.type === 'stats').items.map((i) => [i.label, i.value]))
  assert.equal(st['Requests today'], Number(q(`select count(*) from ${S}.usage where status <> 'quota'`)))
  assert.equal(st['Over quota today'], Number(q(`select count(*) from ${S}.usage where status = 'quota'`)))
  assert.deepEqual(findBlock(a.blocks, (x) => x.type === 'chart').series.map((s) => s.name), ['requests', 'tokens (thousands)'])
  assert.equal(findBlock(a.blocks, (x) => x.type === 'alert'), null, 'the key is set')
  assert.doesNotMatch(JSON.stringify(a), new RegExp(KEY))
  let users = findBlock(a.blocks, (x) => x.type === 'table' && x.id === 'users')
  const row = users.rows.find((r) => r.id === alice.id)
  assert.equal(row.email, alice.email)
  assert.equal(row.quota, '50 / 50000')
  // Edit in a dialog: errors stay in the dialog, then a save.
  a = await ui({ action: 'edit', values: { id: alice.id } })
  const m = findBlock(a.blocks, (x) => x.type === 'modal')
  assert.equal(findBlock(m.blocks, (x) => x.type === 'form').id, 'edit_quota')
  a = await ui({ action: 'set_quota', target: 'edit_quota', values: { user: alice.id, requests_per_day: -1, tokens_per_day: 'x' } })
  assert.deepEqual(Object.keys(a.errors).sort(), ['requests_per_day', 'tokens_per_day'])
  assert.equal(findBlock(a.blocks, (x) => x.type === 'modal').open, true)
  a = await ui({ action: 'set_quota', target: 'edit_quota', values: { user: alice.id, requests_per_day: 7, tokens_per_day: 700, note: 'beta' } })
  assert.equal(a.close, true)
  assert.match(a.toast.text, /7 requests, 700 tokens per day/)
  users = findBlock(a.blocks, (x) => x.type === 'table' && x.id === 'users')
  assert.deepEqual([users.rows.find((r) => r.id === alice.id).quota, users.rows.find((r) => r.id === alice.id).own], ['7 / 700', true])
  assert.equal((await ui({ action: 'set_quota', target: 'quota', values: { user: '', requests_per_day: 1, tokens_per_day: 1 } })).errors.user, 'Pick a user.')
  a = await ui({ action: 'reset', values: { id: alice.id } })
  assert.equal(a.toast.text, 'The default limits apply again.')
  assert.equal(q(`select count(*) from ${S}.quotas where user_id = '${alice.id}'`), '0')
  // The test prompt goes through provider.ts and is logged without a user.
  assert.match((await ui({ action: 'test', values: { model: 'gpt-5', prompt: '', max_tokens: 0 } })).errors.model, /allowed model/)
  const n = calls().length
  a = await ui({ action: 'test', target: 'test', values: { model: 'claude-sonnet-5-5', prompt: '<b>Ping</b>', max_tokens: 50 } })
  assert.equal(a.toast.text, 'The provider answered')
  assert.equal(findBlock(a.blocks, (x) => x.type === 'card').title, 'Answer of claude-sonnet-5-5 (10 in, 5 out, stop: end_turn)')
  assert.equal(findBlock(a.blocks, (x) => x.type === 'code').text, 'echo: <b>Ping</b>')
  assert.equal(calls().length - n, 1)
  assert.equal(q(`select coalesce(user_id::text, 'panel') || '|' || model from ${S}.usage order by id desc limit 1`), 'panel|claude-sonnet-5-5')
  a = await ui({ action: 'test', values: { model: 'claude-sonnet-5-5', prompt: 'FAIL500', max_tokens: 50 } })
  assert.equal(findBlock(a.blocks, (x) => x.type === 'alert').title, 'The test failed')
  assert.equal((await ctx.fn(`${ID}-ui`, { jwt: proj.serviceKey, body: { ui: 1, page: 'usage', action: null } })).status, 404)
})

test('retention, uninstall', b, async () => {
  q(`update ${S}.usage set at = now() - interval '40 days' where user_id = '${bob.id}'`)
  sqlAs(proj.ref, `select ${S}.prune()`, pluginLogin(proj.ref, ID))
  assert.equal(q(`select count(*) from ${S}.usage where user_id = '${bob.id}'`), '0')
  await ctx.uninstall(ID)
  assert.equal(q(`select count(*) from pg_namespace where nspname = '${S}'`), '0')
})
