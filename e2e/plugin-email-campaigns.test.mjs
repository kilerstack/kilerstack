// The email-campaigns catalog plugin (plugins/email-campaigns) in a real project, against a local SMTP sink:
// who gets a mail, the approval rules, the message, unsubscribe, and what happens when the mail server fails.
// The test installs a copy whose net: list names the sink and whose cron job runs every 2 seconds.
//
//   KILERSTACK_FUNCTIONS=builtin node --test plugin-email-campaigns.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { BUILTIN, PLUGINS_DIR, pluginContext, sqlAs, copyPlugin, findBlock, hostForContainers, sleep } from './helpers/plugins.mjs'
import { startSmtpSink } from './helpers/smtp-sink.mjs'

const ID = 'email-campaigns'
const S = 'plugin_email_campaigns'
const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }
const HTML = (x) => `<html><head><title>no</title></head><body><p>${x} &amp; more</p><a href="https://example.com/offer">Open</a><p><a href="{{ unsubscribe_url }}">Stop</a><br>{{sender_address}}</p></body></html>`
let srv, proj, ctx, work, sink, hook = () => null
let en, tr, premium, no, never, guestless

const q = (sql) => sqlAs(proj.ref, sql)
const setUser = (u, data) => fetch(`${proj.url}/auth/v1/user`, { method: 'PUT', headers: { apikey: proj.anonKey, authorization: `Bearer ${u.jwt}`, 'content-type': 'application/json' }, body: JSON.stringify({ data }) })
  .then(async (r) => { assert.equal(r.status, 200, await r.text()) })
const consent = (u, granted, locale) => setUser(u, { marketing_email: { granted, at: new Date().toISOString(), locale } })
const metadata = (u) => JSON.parse(q(`select raw_user_meta_data from auth.users where id = '${u.id}'`))
const status = (id) => q(`select status from ${S}.campaigns where id = ${id}`)
const recipients = (id) => q(`select coalesce(string_agg(status, ',' order by status), '') from ${S}.recipients where campaign_id = ${id}`)

async function until(what, fn, ms = 40000) {
  const end = Date.now() + ms
  for (;;) {
    if (fn()) return
    if (Date.now() > end) throw new Error(`timeout: ${what}`)
    await sleep(300)
  }
}

// parse reads the message: headers (unfolded, encoded words decoded) and the two parts.
function parse(raw) {
  const cut = raw.indexOf('\r\n\r\n')
  const headers = {}
  for (const l of raw.slice(0, cut).replace(/\r\n[ \t]+/g, ' ').split('\r\n')) headers[l.slice(0, l.indexOf(':')).toLowerCase()] = l.slice(l.indexOf(':') + 1).trim()
  for (const k of Object.keys(headers)) headers[k] = headers[k].replace(/\?= =\?/g, '?==?').replace(/=\?UTF-8\?B\?([^?]*)\?=/g, (_, x) => Buffer.from(x, 'base64').toString('utf8'))
  const boundary = /boundary="([^"]+)"/.exec(headers['content-type'])[1]
  const parts = raw.slice(cut).split(`--${boundary}`).slice(1, 3).map((p) => Buffer.from(p.slice(p.indexOf('\r\n\r\n')).replace(/\s/g, ''), 'base64').toString('utf8'))
  return { headers, text: parts[0], html: parts[1] }
}

// page drives the Campaigns page and keeps its signed state, like the panel.
function session() {
  let state
  return async (action, values = {}) => {
    const r = await ctx.ui(ID, 'campaigns', { action, values, ...(state ? { state } : {}) })
    if (r.state) state = r.state
    const bad = findBlock(r.blocks, (x) => x.type === 'invalid')
    assert.equal(bad, null, JSON.stringify(bad))
    return r
  }
}

async function draft(ui, { name = 'Offer', premium = false, texts = { en: 'Hello' } } = {}) {
  await ui('back')
  await ui('create', { name, default_locale: 'en', exclude_premium: premium })
  for (const [locale, subject] of Object.entries(texts)) {
    const r = await ui('save_text', { locale, subject, html: HTML(subject) })
    assert.equal(r.errors, undefined, JSON.stringify(r.errors))
  }
  return Number(q(`select max(id) from ${S}.campaigns`))
}

async function approve(ui) {
  const t = await ui('test', { to: 'owner@example.com' })
  assert.equal(t.toast.tone, 'ok', t.toast.text)
  const btn = findBlock(t.blocks, (x) => x.action === 'approve')
  assert.ok(btn, 'the approve button')
  return ui('approve', btn.values)
}

before(async () => {
  if (!BUILTIN) return
  work = fs.mkdtempSync(path.join(os.tmpdir(), 'e2e-mail-'))
  sink = await startSmtpSink({ hook: (...a) => hook(...a) })
  srv = await startServer()
  proj = await createProject(srv, `e2e-mail-${Date.now()}`)
  ctx = await pluginContext(srv, proj)
  await ctx.installCatalog('revenuecat-sync')
})

after(async () => {
  sink?.stop()
  await ctx?.close()
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  await srv?.stop()
  if (work) fs.rmSync(work, { recursive: true, force: true })
})

test('every function has the same mail.ts', () => {
  const read = (f) => fs.readFileSync(path.join(PLUGINS_DIR, ID, 'functions', f, 'mail.ts'), 'utf8')
  for (const f of ['ui', 'unsubscribe']) assert.equal(read(f), read('deliver'), f)
})

test('install; the shipped manifest names one mail host and keeps TLS on', b, async () => {
  const shipped = fs.readFileSync(path.join(PLUGINS_DIR, ID, 'kilerstack-plugin.yaml'), 'utf8')
  assert.deepEqual(shipped.match(/net:\S+/g).filter((x) => !x.startsWith('net: ')), ['net:smtp-relay.brevo.com'])
  assert.match(shipped, /smtp_security.*default: starttls/)
  const dry = await ctx.api('POST', '/install-from-catalog?dry_run=true', { id: ID })
  assert.equal(dry.status, 200, dry.text)
  const host = hostForContainers()
  await ctx.installDir(copyPlugin(work, ID, (m) => m.replace('  - cron\n', `  - cron\n  - net:${host}:${sink.port}\n`).replace('schedule: "* * * * *"', 'schedule: "2 seconds"')))
  assert.equal((await ctx.health(ID)).healthy, true)
  const r = await session()(null)
  assert.match(JSON.stringify(r.blocks), /Finish the setup/)
  await ctx.secrets(ID, { SMTP_USER: 'user', SMTP_PASSWORD: 'secret-password-1' })
  await ctx.settings(ID, { from_name: 'Örnek "App"', from_email: 'news@example.com', sender_address: 'Örnek Ltd <Dublin>', public_url: proj.url,
    smtp_host: host, smtp_port: sink.port, smtp_security: 'none' })
  assert.doesNotMatch(JSON.stringify((await session()(null)).blocks), /Finish the setup/)
  assert.equal((await session()('check')).toast.tone, 'ok')
})

test('the audience: only an explicit yes, never blocked, subscribers on request', b, async () => {
  ;[en, tr, premium, no, never, guestless] = [await ctx.signUp(), await ctx.signUp(), await ctx.signUp(), await ctx.signUp(), await ctx.signUp(), await ctx.signUp()]
  await consent(en, true, 'en')
  await consent(tr, true, 'tr')
  await consent(premium, true, 'fr')
  await consent(no, false, 'en')
  await setUser(guestless, { marketing_email: { granted: 'true' } }) // text, not the boolean
  q(`insert into plugin_revenuecat_sync.subscriptions (app_user_id, user_id, entitlement_id, status, last_event_at) values ('${premium.id}', '${premium.id}', 'premium', 'active', now())`)
  const n = (p) => q(`select count(*) from ${S}.audience(${p})`)
  assert.equal(n(false), '3')
  assert.equal(n(true), '2')
  await ctx.ui(ID, 'blocked', { action: 'block', values: { email: en.email.toUpperCase(), reason: 'complaint' } })
  assert.equal(n(true), '1')
  assert.equal(findBlock((await ctx.ui(ID, 'blocked')).blocks, (x) => x.type === 'invalid'), null)
  assert.doesNotMatch(q(`select email_hash from ${S}.blocked`), /@/)
  await ctx.ui(ID, 'blocked', { action: 'unblock', values: { email: en.email } })
  assert.equal(n(true), '2')
  // Without revenuecat-sync the count of non-subscribers fails instead of counting everybody.
  assert.equal((await ctx.api('POST', '/revenuecat-sync/disable')).status, 200)
  assert.throws(() => sqlAs(proj.ref, `select count(*) from ${S}.audience(true)`, `p_${proj.ref}_pl_email_campaigns`), /revenuecat-sync/)
  assert.equal((await ctx.api('POST', '/revenuecat-sync/enable')).status, 200)
})

test('a text needs the unsubscribe link and the address; an approval needs a test of this version', b, async () => {
  const ui = session()
  const id = await draft(ui, { name: 'Rules', texts: {} })
  let r = await ui('save_text', { locale: 'en', subject: 'Hi', html: '<p>Hi {{name}}</p>' })
  assert.match(r.errors.html, /unsubscribe_url.*sender_address.*name/)
  await ui('save_text', { locale: 'en', subject: 'Hi', html: HTML('Hi') })
  r = await ui('approve', { expected: 3 })
  assert.match(r.toast.text, /test mail/)
  await ui('test', { to: 'owner@example.com' })
  await ui('save_text', { locale: 'en', subject: 'Hi 2', html: HTML('Hi 2') })
  r = await ui('approve', { expected: 3 })
  assert.match(r.toast.text, /test mail/, 'an edit needs a new test')
  await ui('test', { to: 'owner@example.com' })
  r = await ui('approve', { expected: 2 })
  assert.match(r.toast.text, /changed from 2 to 3/)
  assert.equal(status(id), 'draft')
  assert.equal(recipients(id), '')
  await ui('delete')
  assert.equal(status(id), '')
})

test('a campaign: the right people, language and headers; each person once', b, async () => {
  const ui = session()
  sink.messages.length = 0
  const id = await draft(ui, { premium: true, texts: { en: 'Five cards', tr: 'Kaldığın yerden beş kart, şimdi çok daha uzun bir başlıkla deniyoruz' } })
  const r = await approve(ui)
  assert.equal(r.toast.text, 'Sending to 2 people')
  assert.deepEqual(sink.messages.map((m) => m.to[0]), ['owner@example.com', 'owner@example.com'], 'only the test mails so far')
  sink.messages.length = 0
  await until('done', () => status(id) === 'done')
  await sleep(5000) // two more cron runs send nothing
  assert.deepEqual(sink.messages.map((m) => m.to[0]).sort(), [en.email, tr.email].sort())
  const raw = sink.messages.find((m) => m.to[0] === tr.email)
  const m = parse(raw.raw)
  assert.equal(raw.from, 'news@example.com')
  assert.equal(m.headers.subject, 'Kaldığın yerden beş kart, şimdi çok daha uzun bir başlıkla deniyoruz')
  assert.equal(m.headers.from, 'Örnek "App" <news@example.com>')
  assert.ok(raw.raw.split('\r\n').every((l) => l.length <= 998))
  assert.equal(m.headers['list-unsubscribe-post'], 'List-Unsubscribe=One-Click')
  assert.match(m.html, /&#214;|Örnek Ltd &#60;Dublin&#62;/)
  assert.doesNotMatch(m.html, /\{\{/)
  assert.match(m.text, /& more\nOpen \(https:\/\/example\.com\/offer\)/)
  assert.match(m.text, /offer\)\n+Stop \(http/)
  assert.doesNotMatch(m.text, /<(p|a|br|title)|^no/)
  assert.equal(parse(sink.messages.find((x) => x.to[0] === en.email).raw).headers.subject, 'Five cards')
  assert.equal(q(`select count(*) from information_schema.columns where table_schema = '${S}' and table_name = 'recipients' and column_name like '%mail%'`), '0')

  // The link: GET changes nothing, a changed token is refused, POST writes the refusal and keeps other metadata.
  await setUser(tr, { theme: 'dark' })
  const url = m.headers['list-unsubscribe'].slice(1, -1)
  assert.ok(url.startsWith(proj.url))
  const get = await fetch(url)
  assert.equal(get.status, 200)
  assert.match(get.headers.get('content-type'), /text\/html/)
  assert.match(await get.text(), /<form method="post">/)
  assert.equal(metadata(tr).marketing_email.granted, true)
  const other = url.replace(tr.id, en.id)
  assert.equal((await fetch(other, { method: 'POST' })).status, 400)
  assert.equal(metadata(en).marketing_email.granted, true)
  const post = await fetch(url, { method: 'POST', headers: { 'content-type': 'application/x-www-form-urlencoded' }, body: 'List-Unsubscribe=One-Click' })
  assert.equal(post.status, 200)
  assert.match(await post.text(), /almayacaksın/)
  const md = metadata(tr)
  assert.equal(md.marketing_email.granted, false)
  assert.equal(md.marketing_email.source, 'email')
  assert.equal(md.marketing_email.locale, 'tr')
  assert.equal(md.theme, 'dark')
  assert.equal(q(`select count(unsubscribed_at) from ${S}.recipients where campaign_id = ${id}`), '1')
  await consent(tr, true, 'tr') // the user may turn it on again in the app
  assert.equal(q(`select count(*) from ${S}.audience(true)`), '2')
})

test('consent withdrawn after the approval, a deleted user, pause and cancel', b, async () => {
  const ui = session()
  await ctx.settings(ID, { per_day: 1 }) // the cap is used up: approved mails wait
  const id = await draft(ui)
  await approve(ui)
  sink.messages.length = 0
  await sleep(4000)
  assert.equal(recipients(id), 'queued,queued,queued')
  await consent(en, false, 'en')
  q(`delete from auth.users where id = '${premium.id}'`)
  assert.equal(recipients(id), 'queued,queued,skipped')
  assert.equal(q(`select count(*) from ${S}.recipients where user_id = '${premium.id}'`), '0')
  await ui('pause')
  await ctx.settings(ID, { per_day: 1000 })
  await sleep(4000)
  assert.equal(sink.messages.length, 0, 'paused')
  await ui('resume')
  await until('done', () => status(id) === 'done')
  assert.deepEqual(sink.messages.map((m) => m.to[0]), [tr.email])
  assert.equal(recipients(id), 'sent,skipped,skipped')
  await consent(en, true, 'en')
  await ctx.settings(ID, { per_day: 1 })
  const id2 = await draft(ui)
  await approve(ui)
  await ui('cancel')
  assert.equal(status(id2), 'cancelled')
  assert.equal(recipients(id2), 'skipped,skipped')
  await ctx.settings(ID, { per_day: 1000 })
})

test('failures: 4xx waits, 5xx fails, a broken connection after the text is never sent again', b, async () => {
  const ui = session()
  let ends = 0
  hook = (cmd, line) => (cmd === 'RCPT' && line.includes(en.email) ? '451 4.7.1 later <' + en.email + '>' : null)
  let id = await draft(ui)
  await approve(ui)
  await until('one queued, one sent', () => recipients(id) === 'queued,sent')
  assert.equal(q(`select error || '|' || (next_at > now() + interval '8 minutes') from ${S}.recipients where campaign_id = ${id} and status = 'queued'`), 'RCPT TO: 451 4.7.1 later <[address]>|true')
  hook = () => null
  q(`update ${S}.recipients set next_at = now() where campaign_id = ${id}`)
  await until('done', () => status(id) === 'done')
  assert.equal(recipients(id), 'sent,sent')

  hook = (cmd, line, m) => (cmd === 'END' && m.to[0] === en.email ? (ends++, 'drop') : cmd === 'RCPT' && line.includes(tr.email) ? '550 5.1.1 no such user' : null)
  id = await draft(ui)
  await approve(ui)
  await until('done', () => status(id) === 'done')
  await sleep(4000)
  assert.equal(recipients(id), 'failed,unknown')
  assert.equal(ends, 1, 'the text went out once')

  // The server is down: no row is touched, and the send goes on when it is back.
  hook = () => null
  id = await draft(ui)
  const t = await ui('test', { to: 'owner@example.com' })
  hook = (cmd) => (cmd === 'EHLO' ? '421 4.3.2 closed' : null)
  await ui('approve', findBlock(t.blocks, (x) => x.action === 'approve').values)
  await sleep(5000)
  assert.equal(recipients(id), 'queued,queued')
  assert.equal(q(`select sum(attempts) from ${S}.recipients where campaign_id = ${id}`), '0')
  hook = () => null
  await until('done', () => status(id) === 'done')
})

test('five failures in a row pause the campaign', b, async () => {
  for (let i = 0; i < 5; i++) await consent(await ctx.signUp(), true, 'en')
  const ui = session()
  const id = await draft(ui)
  const t = await ui('test', { to: 'owner@example.com' })
  hook = (cmd) => (cmd === 'MAIL' ? '550 5.7.1 sender refused' : null)
  await ui('approve', findBlock(t.blocks, (x) => x.action === 'approve').values)
  await until('paused', () => status(id) === 'paused')
  assert.equal(recipients(id), 'failed,failed,failed,failed,failed,queued,queued')
  assert.match(JSON.stringify((await ui(null)).blocks), /5 mails in a row failed.*sender refused/)
  hook = () => null
})

test('clients reach only unsubscribe; no log shows the password or an address', b, async () => {
  for (const s of ['deliver', 'ui']) assert.equal((await ctx.fn(`${ID}-${s}`, { jwt: proj.serviceKey, body: {} })).status, 404)
  assert.equal((await fetch(`${proj.url}/functions/v1/${ID}-unsubscribe?t=x&l=__proto__`)).status, 400)
  assert.throws(() => sqlAs(proj.ref, `select * from ${S}.link_key`, 'authenticated'), /permission denied/)
  const logs = await srv.admin.request('GET', `/projects/${proj.ref}/functions/logs?tail=2000`)
  assert.doesNotMatch(logs.json.logs, /secret-password-1/)
  assert.ok(![en, tr].some((u) => logs.json.logs.includes(u.email)))
  await ctx.uninstall(ID)
})
