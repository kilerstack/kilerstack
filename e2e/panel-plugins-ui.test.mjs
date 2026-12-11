// Server-driven plugin pages (docs/plugins.md, "Server-driven pages", Phase 2): the fixture plugin ui-demo has
// a ui function that uses every component of the catalog, and actions that break the protocol on purpose.
// The test drives it through the panel (as htmx does) and through the admin API (tokens).
//
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test panel-plugins-ui.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { panelSession, text } from './helpers/panel.mjs'
import { BUILTIN, pluginContext, sqlAs, tarOf, sleep } from './helpers/plugins.mjs'

const FIXTURE = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'plugins', 'ui-demo')
const ID = 'ui-demo'
const stamp = Date.now()
const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }
const HOSTILE = [/<script>alert/, /<img src=x/i, /href="javascript:/i, /onerror=alert\(\d\)>/]
let srv, proj, ctx, p, roToken
const tokens = []

const base = () => `/projects/${proj.ref}/plugins/${ID}`
const q = (sql) => sqlAs(proj.ref, sql)
const stateOf = (html) => html.match(/name="_state" value="([^"]*)"/)[1]
const noMarkup = (html, where) => { for (const re of HOSTILE) assert.doesNotMatch(html, re, `${where}: ${re}`) }
const toastOf = (r) => JSON.parse(r.headers.get('hx-trigger') ?? '{}').showToast

/** act posts an action as the panel's htmx does (fields named <kind>:<name>). It waits on the rate limit. */
async function act(fields, page = 'main') {
  for (let i = 0; ; i++) {
    const r = await p.hx(`${base()}/pages/${page}/_ui`, 'POST', fields)
    if (r.status !== 200 || !/too many calls/.test(r.text) || i > 20) return r
    await sleep(300)
  }
}

/** view loads a page; it waits on the rate limit like act. */
async function view(page) {
  for (let i = 0; ; i++) {
    const r = await p.html(`${base()}/pages/${page}`)
    if (!/too many calls/.test(r.text) || i > 20) return r
    await sleep(300)
  }
}

async function token(name, extra) {
  const r = await srv.admin.request('POST', '/tokens', { name: `${name}-${stamp}`, ...extra })
  assert.equal(r.status, 201, r.text)
  tokens.push(r.json.id)
  return r.json.token
}

async function uiAPI(tok, body, page = 'main') {
  for (let i = 0; ; i++) {
    const r = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/plugins/${ID}/ui/${page}`, {
      method: 'POST', headers: { authorization: `Bearer ${tok}`, 'content-type': 'application/json' }, body: typeof body === 'string' ? body : JSON.stringify(body),
    })
    const t = await r.text()
    if (r.status !== 429 || i > 20) return { status: r.status, text: t, json: (() => { try { return JSON.parse(t) } catch { return null } })() }
    await sleep(300)
  }
}

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-panel-ui-${stamp}`)
  ctx = await pluginContext(srv, proj)
  p = await panelSession(srv)
  roToken = await token('e2e-ui-ro', { read_only: true })
})

after(async () => {
  for (const id of tokens) await srv.admin.request('DELETE', `/tokens/${id}`).catch(() => {})
  await ctx?.close()
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  await srv?.stop()
})

test('the fixture installs; its ui function is not reachable at /functions/v1', b, async () => {
  const r = await ctx.installDir(FIXTURE)
  assert.equal(r.status, 'installed')
  assert.deepEqual(r.functions, ['ui-demo-ui'])
  for (const method of ['GET', 'POST']) {
    const f = await ctx.fn('ui-demo-ui', { method, jwt: proj.serviceKey, body: method === 'POST' ? { ui: 1, page: 'main', action: 'wipe' } : undefined })
    assert.equal(f.status, 404, `${method} ${f.text}`)
  }
  assert.equal(q('select count(*) from plugin_ui_demo.items'), '5', 'nothing ran')
})

test('render: every component, the sidebar entries, hostile strings stay text', b, async () => {
  const r = await view('main')
  assert.equal(r.status, 200)
  const h = r.text
  assert.match(h, new RegExp(`href="${base()}/pages/main"`))
  assert.match(h, new RegExp(`href="${base()}/pages/other"`))
  for (const want of ['id="ui-root"', 'class="ui-page"', 'class="pl-stats"', 'ui-grid ui-cols-2', 'role="tablist"', '<details class="ui-section"',
    '<dialog id="ui-add" class="ui-modal"', '<dialog id="ui-sure"', 'class="ui-form"', 'class="ui-table"', 'class="ui-cell-edit"', 'data-ui-selall',
    '<svg class="ui-svg ui-chart-line"', '<svg class="ui-svg ui-chart-bar"', 'class="ui-log-lines"', 'class="ui-code"', '<details class="ui-json"',
    'empty-card ui-empty', 'class="ui-download"', 'class="badge', 'banner pl-alert', 'class="pl-md"', '<hr class="ui-divider">',
    'type="date"', 'type="datetime-local"', 'type="password"', 'data-ui-json', 'multiple', 'data-ui-refresh="30"']) {
    assert.ok(h.includes(want), `page lacks ${want}`)
  }
  // Newest log line first.
  assert.ok(h.indexOf('newer line') < h.indexOf('older line'))
  // Hostile text in labels, titles, cells, badges, chart labels, markdown and help is escaped.
  noMarkup(h, 'page')
  assert.ok((h.match(/&lt;script&gt;alert\(1\)&lt;\/script&gt;/g) ?? []).length >= 10)
  assert.match(h, /bad \(javascript:alert\(1\)\)/, 'a javascript: markdown link stays text')
  assert.match(h, /href="https:\/\/docs\.example\.com\/guide" rel="noopener noreferrer" target="_blank"/)
  assert.match(text(h), /This link block cannot be shown\. link: href must be a panel path/)
  assert.match(h, /href="\/projects"/, 'a panel path link')
  // The user picker: the plugin may read auth.users.
  assert.match(h, new RegExp(`hx-get="${base()}/_users"`))
})

test('submit a form: a field error is shown next to the field and keeps the input; then it saves', b, async () => {
  const st = stateOf((await view('main')).text)
  let r = await act({ _state: st, _action: 'save', _target: 'new', 's:title': 'x'.repeat(30), 'n:n': '5' })
  assert.equal(r.status, 200)
  assert.match(r.text, /<dialog id="ui-add" class="ui-modal" aria-labelledby="ui-add-t" data-ui-open>/, 'the dialog opens again')
  assert.match(r.text, /aria-invalid="true" aria-describedby="ui-new-title-help ui-new-title-err"/)
  assert.match(r.text, /<div class="err" id="ui-new-title-err">At most 20 characters\. &lt;script&gt;/)
  assert.match(r.text, /name="s:title"[^>]*value="x{30}"/, 'the input stays')
  noMarkup(r.text, 'form error')
  // Bad JSON never reaches the plugin: the panel shows the error itself.
  r = await act({ _state: st, _action: 'save', _target: 'new', 's:title': 'ok', 'n:n': '5', 'j:meta': '{"a":' })
  assert.match(r.text, /id="ui-new-meta-err">Not valid JSON/)
  assert.equal(q("select count(*) from plugin_ui_demo.items where title = 'ok'"), '0')
  // Every field type arrives typed; the secret is never drawn again.
  r = await act({ _state: st, _action: 'save', _target: 'new', 's:title': 'typed', 's:note': 'n', 'n:n': '7', 's:kind': 'b', 'm:tags': ['x', 'z'],
    'b:on_air': ['false', 'true'], 's:day': '2026-12-24', 's:at': '2026-12-24T10:30', 's:owner': '', 's:token': 'sek-ret', 'j:meta': '{"a": [1, 2]}' })
  assert.equal(toastOf(r).value, 'Saved typed')
  assert.doesNotMatch(r.text, /data-ui-open>/, 'close: true')
  assert.doesNotMatch(r.text, /sek-ret/)
  const last = r.text.match(/<summary>Last values<\/summary><pre><code>([^<]*)<\/code>/)[1].replaceAll('&#34;', '"')
  assert.deepEqual(JSON.parse(last), { title: 'typed', note: 'n', n: 7, kind: 'b', tags: ['x', 'z'], on_air: true, day: '2026-12-24',
    at: '2026-12-24T10:30', owner: '', meta: { a: [1, 2] }, token_set: true })
  assert.equal(q("select n || '|' || on_air from plugin_ui_demo.items where title = 'typed'"), '7|true')
})

test('buttons: confirm text, editable table save, bulk delete, paging, tabs kept in the state', b, async () => {
  let r = await view('main')
  let st = stateOf(r.text)
  assert.match(r.text, /hx-confirm="Delete every item\?"/)
  assert.match(r.text, /hx-confirm="Delete this item\?"/)
  // Inline edits (number and toggle).
  r = await act({ _state: st, _action: 'edit', _target: 'items', _values: JSON.stringify({ id: 1, column: 'n' }), 'n:value': '42' })
  assert.equal(toastOf(r).value, 'Changed n of 1 to 42')
  r = await act({ _state: st, _action: 'edit', _target: 'items', _values: JSON.stringify({ id: 1, column: 'on_air' }), 'b:value': 'false' })
  assert.equal(toastOf(r).value, 'Changed on_air of 1 to false')
  assert.equal(q('select n || \'|\' || on_air from plugin_ui_demo.items where id = 1'), '42|false')
  // Paging: the next page comes from the function; the page is kept in the signed state.
  r = await act({ _state: st, _action: 'page', _target: 'items', _values: JSON.stringify({ page: 2, page_size: 2 }) })
  assert.match(text(r.text), /Rows 3-4 of 6/)
  st = stateOf(r.text)
  r = await act({ _state: st })
  assert.match(text(r.text), /Rows 3-4 of 6/, 'a reload keeps the page')
  // Tabs with an action: the active tab is in the state.
  r = await act({ _state: st, _action: 'tab', _target: 'tabs', _values: JSON.stringify({ tab: 'b' }) })
  assert.match(r.text, /id="ui-tabs-b-tab" aria-controls="ui-tabs-b" aria-selected="true"/)
  assert.match(r.text, /id="ui-tabs-a" aria-labelledby="ui-tabs-a-tab" class="ui-tabpanel" tabindex="0" hidden/)
  st = stateOf(r.text)
  assert.match((await act({ _state: st })).text, /id="ui-tabs-b-tab" aria-controls="ui-tabs-b" aria-selected="true"/)
  // Bulk delete with the checked rows; a row action.
  r = await act({ _state: st, _action: 'del_many', _target: 'items', _values: '{}', 'm:ids': ['3', '4'] })
  assert.equal(toastOf(r).value, 'Deleted 2')
  r = await act({ _state: st, _action: 'del', _target: 'items', _values: JSON.stringify({ id: 5 }) })
  assert.equal(toastOf(r).value, 'Deleted 5')
  assert.equal(q('select string_agg(id::text, \',\' order by id) from plugin_ui_demo.items where id < 100'), '1,2')
})

test('modal open and close from the answer, toast, refresh, redirect, target and user', b, async () => {
  const st = stateOf((await view('main')).text)
  let r = await act({ _state: st, _action: 'open' })
  assert.match(r.text, /data-ui-open>/)
  r = await act({ _state: st, _action: 'close' })
  assert.doesNotMatch(r.text, /data-ui-open>/)
  assert.match(r.text, /data-ui-refresh="30"[^>]*hx-trigger="every 30s"/)
  r = await act({ _state: st, _action: 'echo', _target: 'x1' })
  assert.equal(toastOf(r).value, 'You are admin (panel), target x1')
  r = await act({ _state: st, _action: 'go' })
  assert.equal(r.status, 204)
  assert.equal(r.headers.get('hx-redirect'), `${base()}/pages/other`)
  const o = await view('other')
  assert.match(text(o.text), /The other page\./)
  assert.match(o.text, new RegExp(`href="${base()}/pages/main"`))
})

test('download: a plain form post answers the file', b, async () => {
  await sleep(1200) // the earlier tests used the rate limit of the plugin
  const st = stateOf((await view('main')).text)
  const body = new URLSearchParams({ _csrf: p.csrf, _state: st, _action: 'export', _target: '', _values: '{}' }).toString()
  const r = await p.html(`${base()}/pages/main/_download`, { method: 'POST', headers: { origin: p.origin, 'content-type': 'application/x-www-form-urlencoded' }, body })
  assert.equal(r.status, 200)
  assert.equal(r.headers.get('content-type'), 'text/csv; charset=utf-8')
  assert.equal(r.headers.get('content-disposition'), 'attachment; filename="items.csv"')
  assert.match(r.headers.get('content-security-policy'), /sandbox/)
  assert.match(r.text, /^id,title\n1,one\n2,<script>alert\(1\)<\/script>\n/)
  // An action that sends no file: back to the page with a message.
  const n = await p.html(`${base()}/pages/main/_download`, { method: 'POST', headers: { origin: p.origin, 'content-type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({ _csrf: p.csrf, _state: st, _action: 'noop' }).toString() })
  assert.equal(n.status, 303)
  // Without the CSRF field the post is refused.
  const bad = await p.html(`${base()}/pages/main/_download`, { method: 'POST', headers: { origin: p.origin, 'content-type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({ _state: st, _action: 'export' }).toString() })
  assert.notEqual(bad.status, 200)
})

test('broken answers show a clear error and the panel stays usable', b, async () => {
  const st = stateOf((await view('main')).text)
  const cases = [
    ['garbage', /the plugin sent a broken answer: the answer is not JSON/],
    ['big', /the answer of the plugin is larger than 256 KB/],
    ['slow', /the plugin did not answer in time \(10 s\)/],
  ]
  for (const [action, msg] of cases) {
    const began = Date.now()
    const r = await act({ _state: st, _action: action })
    assert.equal(r.status, 200, action)
    assert.match(text(r.text), /The plugin page could not be shown\./, action)
    assert.match(text(r.text), msg, action)
    assert.match(r.text, /<button type="button" class="btn" hx-post="[^"]*\/_ui"[^>]*>.*Reload<\/button>/, `${action}: a reload button`)
    assert.equal(toastOf(r).error, true, action)
    assert.match(r.text, new RegExp(`name="_state" value="${st.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}"`), `${action}: the state stays`)
    if (action === 'slow') assert.ok(Date.now() - began < 14000, 'cut after 10 s')
  }
  // An unknown component: an error box in its place, the rest renders.
  let r = await act({ _state: st, _action: 'unknown' })
  assert.match(text(r.text), /This marquee block cannot be shown\. unknown component "marquee"/)
  assert.match(text(r.text), /Still here\./)
  // An exception in the plugin: the SDK answers an error box and a toast, escaped.
  r = await act({ _state: st, _action: 'throw' })
  assert.match(text(r.text), /The plugin failed boom <script>alert\(1\)<\/script>/)
  noMarkup(r.text, 'exception')
  assert.equal(toastOf(r).error, true)
  // And the page works again.
  r = await act({ _state: st, _action: 'noop' })
  assert.match(r.text, /class="ui-table"/)
  assert.doesNotMatch(r.text, /could not be shown/)
})

test('state: a forged or foreign state is refused', b, async () => {
  const st = stateOf((await view('main')).text)
  const parts = st.split('.')
  const forged = [parts[0], Buffer.from('{"tab":"b","page":9}').toString('base64url'), parts[2], parts[3]].join('.')
  let r = await act({ _state: forged })
  assert.match(text(r.text), /the page state is not valid \(changed, expired or from another page\)/)
  r = await act({ _state: st }, 'other')
  assert.match(text(r.text), /the page state is not valid/, 'the state of page main is not valid on page other')
  r = await act({ _state: 'v1.e30.1.AAAA' })
  assert.match(text(r.text), /the page state is not valid/)
  const a = await uiAPI(ctx.token, { state: forged })
  assert.equal(a.status, 400)
})

test('tokens: a read-only token can view but not act; scope and limits of the route', b, async () => {
  let r = await uiAPI(roToken, {})
  assert.equal(r.status, 200, r.text)
  assert.equal(r.json.ui, 1)
  assert.equal(r.json.refresh, 30)
  assert.match(r.json.state, /^v1\./)
  r = await uiAPI(roToken, { action: 'wipe' })
  assert.equal(r.status, 403)
  assert.match(r.json.message, /read-only/)
  assert.equal(q('select count(*) > 0 from plugin_ui_demo.items'), 't', 'nothing was wiped')
  // A token scoped to this project may act (internal/admin/scope_test.go covers other projects).
  const mine = await token('e2e-ui-mine', { projects: [proj.ref] })
  assert.equal((await uiAPI(mine, { action: 'noop' })).status, 200)
  // The user of a token is its name.
  r = await uiAPI(ctx.token, { action: 'echo', target: 't1' })
  assert.match(r.json.toast.text, /^You are e2e-plugin-\S+ \(token\), target t1$/)
  // Bad input: unknown keys, bad names, a body over 64 KB.
  assert.equal((await uiAPI(ctx.token, { html: '<b>' })).status, 400)
  assert.equal((await uiAPI(ctx.token, { action: 'a b' })).status, 400)
  assert.equal((await uiAPI(ctx.token, { values: { 'a b': 1 } })).status, 400)
  assert.equal((await uiAPI(ctx.token, JSON.stringify({ values: { x: 'y'.repeat(70 << 10) } }))).status, 413)
  // A page that does not exist, or a declarative page id.
  assert.equal((await uiAPI(ctx.token, {}, 'nope')).status, 404)
})

test('rate limit: at most 8 calls per second per plugin', b, async () => {
  await sleep(1500)
  const all = await Promise.all(Array.from({ length: 14 }, () =>
    fetch(`${srv.origin}/api/admin/projects/${proj.ref}/plugins/${ID}/ui/other`, { method: 'POST', headers: { authorization: `Bearer ${ctx.token}` } })
      .then(async (r) => { await r.text(); return r.status })))
  assert.ok(all.filter((s) => s === 429).length >= 4, JSON.stringify(all))
  assert.ok(all.filter((s) => s === 200).length >= 8, JSON.stringify(all))
  await sleep(1500)
  assert.equal((await uiAPI(ctx.token, {}, 'other')).status, 200, 'the bucket fills again')
})

test('the user picker searches auth.users as the plugin login', b, async () => {
  const u = await ctx.signUp()
  const r = await p.hx(`${base()}/_users?s:owner=${encodeURIComponent(u.email.slice(0, 20))}`)
  assert.equal(r.status, 200)
  assert.match(r.text, new RegExp(`<option value="${u.id}">${u.email.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}</option>`))
  const byID = await ctx.api('GET', `/${ID}/users?q=${u.id}`)
  assert.deepEqual(byID.json.users, [{ id: u.id, email: u.email }])
})

test('a disabled plugin answers that it is disabled; uninstall', b, async () => {
  assert.equal((await ctx.api('POST', `/${ID}/disable`)).status, 200)
  const r = await act({ _state: '' })
  assert.match(text(r.text), /plugin ui-demo is disabled/)
  assert.equal((await ctx.api('POST', `/${ID}/enable`)).status, 200)
  await ctx.uninstall(ID)
  assert.equal((await view('main')).status, 404)
})
