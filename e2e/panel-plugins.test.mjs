// Panel acceptance: the Plugins module (docs/plugins.md, Phase 1b). Catalog from a
// KILERSTACK_PLUGINS_DIR fixture directory and a URL catalog served by this test, install
// review and install, setup through the Secrets tab, settings validation, declarative pages
// (escaping), update with a permission diff, disable/enable, uninstall keep/remove.
//
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test panel-plugins.test.mjs
//
// pages-demo has no functions and runs in both runtimes; the notes-demo steps need builtin.
// The test starts its own server (it needs the catalog env vars).
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import http from 'node:http'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import crypto from 'node:crypto'
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { build, startServer, createProject, deleteProject, psql, psqlReload } from './helpers/server.mjs'
import { BIN } from './helpers/env.mjs'
import { panelSession, text } from './helpers/panel.mjs'

const BUILTIN = process.env.KILERSTACK_FUNCTIONS === 'builtin'
const FIXTURES = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'plugins')
const stamp = Date.now()
const HOSTILE = [/<script>alert/, /<img src=x/i, /href="javascript:/i, /onerror=alert\(\d\)>/]

let srv, proj, p, work, catalogDir, remote, roToken
const tokenNames = []
const base = () => `/projects/${proj.ref}/plugins`
const api = (method, rest, body) => srv.admin.request(method, `/projects/${proj.ref}/plugins${rest}`, body)
const q = (sql) => psql(proj.ref, sql).trim()
const tarOf = (dir) => execFileSync('tar', ['-czf', '-', '-C', dir, '.'], { maxBuffer: 16 << 20 })
const ks = (...args) => execFileSync(BIN, args, { encoding: 'utf8' })

/** Copy a fixture and change its manifest (from -> to pairs). */
function variant(name, edits = [], extra = {}) {
  const dir = fs.mkdtempSync(path.join(work, `${name}-`))
  fs.cpSync(path.join(FIXTURES, name), dir, { recursive: true })
  const mf = path.join(dir, 'kilerstack-plugin.yaml')
  let t = fs.readFileSync(mf, 'utf8')
  for (const [from, to] of edits) {
    assert.ok(t.includes(from), `manifest has no ${from}`)
    t = t.replace(from, to)
  }
  fs.writeFileSync(mf, t)
  for (const [f, body] of Object.entries(extra)) fs.writeFileSync(path.join(dir, f), body)
  return dir
}

/** Put a package into the catalog directory and write its index again. */
function toCatalog(dir, id) {
  fs.rmSync(path.join(catalogDir, id), { recursive: true, force: true })
  fs.cpSync(dir, path.join(catalogDir, id), { recursive: true })
  ks('plugin', 'index', catalogDir)
}

/** POST a multipart form with one file, as htmx sends it. */
async function upload(url, buf, name = 'pkg.tar.gz') {
  const fd = new FormData()
  fd.append('package', new Blob([buf], { type: 'application/gzip' }), name)
  return p.html(url, { method: 'POST', headers: { 'hx-request': 'true', 'x-csrf-token': p.csrf, origin: p.origin }, body: fd })
}

const noMarkup = (html, where) => { for (const re of HOSTILE) assert.doesNotMatch(html, re, `${where}: ${re}`) }

before(async () => {
  work = fs.mkdtempSync(path.join(os.tmpdir(), 'e2e-panel-plugins-'))
  build()
  // The local catalog: notes-demo and pages-demo, indexed by the CLI.
  catalogDir = path.join(work, 'catalog')
  fs.mkdirSync(catalogDir)
  for (const id of ['notes-demo', 'pages-demo']) fs.cpSync(path.join(FIXTURES, id), path.join(catalogDir, id), { recursive: true })
  const idx = ks('plugin', 'index', catalogDir)
  assert.match(idx, /wrote .*index\.json \(2 plugins\)/)

  // The URL catalog: hash-demo, whose package does not match its SHA-256.
  const src = variant('pages-demo', [['id: pages-demo', 'id: hash-demo'], ['name: Pages demo', 'name: Hash demo']])
  const remoteSrc = path.join(work, 'remote-src')
  fs.mkdirSync(remoteSrc)
  fs.cpSync(src, path.join(remoteSrc, 'hash-demo'), { recursive: true })
  ks('plugin', 'index', remoteSrc)
  const pkgFile = path.join(work, 'hash-demo-1.0.0.tar.gz')
  const packed = ks('plugin', 'pack', path.join(remoteSrc, 'hash-demo'), '-o', pkgFile)
  const index = fs.readFileSync(path.join(remoteSrc, 'index.json'))
  const good = fs.readFileSync(pkgFile)
  assert.equal(packed.split(' ')[0], crypto.createHash('sha256').update(good).digest('hex'), 'pack prints the SHA-256')
  assert.equal(JSON.parse(index)[0].sha256, packed.split(' ')[0], 'index and pack agree')
  const evil = Buffer.from(good)
  evil[evil.length - 1] ^= 0xff // same size, other bytes
  remote = http.createServer((req, res) => {
    if (req.url === '/cat/index.json') return res.end(index)
    if (req.url === '/cat/hash-demo-1.0.0.tar.gz') return res.end(evil)
    res.statusCode = 404
    res.end()
  })
  await new Promise((r) => remote.listen(0, '127.0.0.1', r))

  srv = await startServer({
    mustSpawn: true,
    env: { KILERSTACK_PLUGINS_DIR: catalogDir, KILERSTACK_PLUGIN_CATALOG_URL: `http://127.0.0.1:${remote.address().port}/cat/index.json` },
  })
  proj = await createProject(srv, `e2e-panel-plugins-${stamp}`)
  await psqlReload(proj.ref, `
    create table public.plugin_e2e_inbox (id bigint generated always as identity primary key, body text not null,
      seen_by_plugin boolean not null default false);
    create table public.plugin_e2e_private (id bigint generated always as identity primary key, secret text);`)
  p = await panelSession(srv)
  const name = `e2e-ppl-ro-${stamp}`
  const t = await srv.admin.request('POST', '/tokens', { name, read_only: true })
  assert.equal(t.status, 201, t.text)
  tokenNames.push(name)
  roToken = t.json.token
})

after(async () => {
  remote?.close()
  if (srv) {
    if (proj) await deleteProject(srv, proj.ref).catch(() => {})
    const list = await srv.admin.request('GET', '/tokens').catch(() => null)
    for (const tk of list?.json?.tokens ?? []) if (tokenNames.includes(tk.name)) await srv.admin.request('DELETE', `/tokens/${tk.id}`)
    await srv.stop()
  }
  if (work) fs.rmSync(work, { recursive: true, force: true })
})

test('the catalog lists the directory and URL plugins with plain-language permissions', async () => {
  const r = await p.html(`${base()}/_catalog`)
  assert.equal(r.status, 200)
  const t = text(r.text)
  assert.match(t, /Notes demo/)
  assert.match(t, /Pages demo/)
  assert.match(t, /Hash demo/)
  assert.match(t, /Read user ids and e-mails/)
  assert.match(t, /Send requests to example\.com/)
  assert.match(t, /Run scheduled jobs/)
  assert.match(t, /remote catalog/)
  if (BUILTIN) {
    assert.doesNotMatch(t, /need the builtin functions runtime/)
    assert.match(r.text, /_catalog\/install\?id=notes-demo/)
  } else {
    assert.match(t, /need the builtin functions runtime/)
    assert.match(r.text, /<button type="button" class="btn-primary" disabled/)
  }
  const c = await srv.admin.request('GET', `/plugins/catalog?ref=${proj.ref}`)
  assert.equal(c.status, 200, c.text)
  assert.deepEqual(c.json.plugins.map((x) => `${x.id}:${x.source}`), ['hash-demo:url', 'notes-demo:dir', 'pages-demo:dir'])
  assert.equal(c.json.functions_builtin, BUILTIN)
  // The empty state of the installed list points to the catalog.
  const l = await p.html(base())
  assert.match(text(l.text), /No plugins installed/)
})

test('a read-only token reads the catalog but cannot install from it', async () => {
  const h = { authorization: `Bearer ${roToken}`, 'content-type': 'application/json' }
  let r = await fetch(`${srv.origin}/api/admin/plugins/catalog?ref=${proj.ref}`, { headers: h })
  assert.equal(r.status, 200)
  r = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/plugins/install-from-catalog`, { method: 'POST', headers: h, body: '{"id":"pages-demo"}' })
  assert.equal(r.status, 403)
})

test('a URL catalog package with a wrong SHA-256 is refused and nothing is installed', async () => {
  const rv = await p.html(`${base()}/_catalog/install?id=hash-demo`)
  assert.equal(rv.status, 200)
  assert.match(text(rv.text), /cannot be installed.*does not match its SHA-256/)
  assert.doesNotMatch(rv.text, /class="pl-confirm"/)
  const r = await p.hx(`${base()}/_install`, 'POST', { id: 'hash-demo' })
  assert.equal(r.status, 422)
  assert.match(text(r.text), /was not installed.*does not match its SHA-256.*nothing was installed/)
  const a = await api('POST', '/install-from-catalog', { id: 'hash-demo' })
  assert.equal(a.status, 502, a.text)
  assert.equal((await api('GET', '')).json.plugins.length, 0)
  assert.equal(q(`select count(*) from pg_namespace where nspname = 'plugin_hash_demo'`), '0')
})

test('notes-demo: the review shows every permission, then install works and needs setup until the secret is set', { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }, async () => {
  const rv = await p.html(`${base()}/_catalog/install?id=notes-demo`)
  assert.equal(rv.status, 200)
  const t = text(rv.text)
  for (const s of ['Read user ids and e-mails', 'read:auth.users(email,id)', 'Read every column of public.plugin_e2e_inbox',
    'read:public.plugin_e2e_inbox', 'Add rows and change columns seen_by_plugin of public.plugin_e2e_inbox (no delete)',
    'write:public.plugin_e2e_inbox(seen_by_plugin)', 'Send requests to example.com', 'net:example.com', 'Run scheduled jobs', 'cron',
    'notes-demo-api', 'notes-demo-probe', 'plugin:notes-demo:tick', 'plugin_notes_demo.on_inbox', 'API_TOKEN', 'max_notes', 'sql/001_init.sql',
    'Permissions and why', 'Offers SQL functions: plugin_notes_demo.note_count_for(text)']) {
    assert.ok(t.includes(s), `review lacks ${s}`)
  }
  const r = await p.hx(`${base()}/_install`, 'POST', { id: 'notes-demo', version: '1.0.0' })
  assert.equal(r.status, 204, r.text)
  assert.equal(r.headers.get('hx-redirect'), `${base()}/notes-demo/secrets`)
  let l = await p.html(base())
  assert.match(text(l.text), /Notes demo notes-demo .*needs-setup.*missing: API_TOKEN/)
  const sec = await p.html(`${base()}/notes-demo/secrets`)
  assert.match(text(sec.text), /Setup is not finished/)
  assert.match(text(sec.text), /not set/)
  // Set it through the Secrets tab; the value never comes back.
  const form = await p.region(`${base()}/notes-demo/_secret-form?key=API_TOKEN`, 'pl-tab')
  assert.match(form.text, /type="password" name="value"/)
  const s = await p.hx(`${base()}/notes-demo/secrets`, 'POST', { key: 'API_TOKEN', value: 'panel-secret-value-123' })
  assert.equal(s.status, 200, s.text)
  assert.doesNotMatch(s.text, /panel-secret-value-123/)
  assert.match(text(s.text), /API_TOKEN .* set/)
  assert.match(JSON.parse(s.headers.get('hx-trigger')).showToast.value, /notes-demo is installed/)
  l = await p.html(base())
  assert.match(text(l.text), /Notes demo notes-demo .*installed/)
  assert.doesNotMatch(text(l.text), /missing: API_TOKEN/)
  // The Permissions tab shows the grants the login really has and the network list.
  const perm = await p.html(`${base()}/notes-demo/permissions`)
  const pt = text(perm.text)
  assert.match(pt, /auth\.users columns SELECT email, id/)
  assert.match(pt, /public\.plugin_e2e_inbox columns INSERT, UPDATE seen_by_plugin/)
  assert.match(pt, /notes-demo-api example\.com/)
  assert.match(pt, /Offers SQL functions: plugin_notes_demo\.note_count_for\(text\)/)
  const fns = await p.html(`${base()}/notes-demo/functions`)
  assert.match(fns.text, new RegExp(`/projects/${proj.ref}/functions/notes-demo-api/logs`))
  // Uninstall with data removed.
  const u = await p.hx(`${base()}/notes-demo/_uninstall`, 'POST', { data: 'remove', confirm: 'notes-demo' })
  assert.equal(u.status, 204, u.text)
  assert.equal(q(`select count(*) from pg_namespace where nspname = 'plugin_notes_demo'`), '0')
})

test('pages-demo: upload review and install, settings validation, setup through Secrets', async () => {
  const pkg = tarOf(path.join(FIXTURES, 'pages-demo'))
  const up = await p.html(`${base()}/_upload`)
  assert.match(up.text, /hx-encoding="multipart\/form-data"/)
  const bad = await upload(`${base()}/_upload`, Buffer.from('not a gzip'))
  assert.equal(bad.status, 422)
  assert.match(text(bad.text), /cannot be installed.*not a gzip stream/)
  const rv = await upload(`${base()}/_upload`, pkg)
  assert.equal(rv.status, 200, rv.text)
  const rt = text(rv.text)
  assert.match(rt, /Pages demo pages-demo 1\.0\.0/)
  assert.match(rt, /No permissions beyond its own schema/)
  assert.match(rt, /API_KEY required/)
  noMarkup(rv.text, 'review README')
  assert.match(rv.text, /&lt;script&gt;alert\(&#39;readme&#39;\)&lt;\/script&gt;/)
  const token = rv.text.match(/name="token" value="([0-9a-f]+)"/)[1]
  assert.equal((await api('GET', '')).json.plugins.length, 0, 'the review installs nothing')
  const r = await p.hx(`${base()}/_install`, 'POST', { token })
  assert.equal(r.status, 204, r.text)
  assert.equal(r.headers.get('hx-redirect'), `${base()}/pages-demo/secrets`)
  assert.equal((await api('GET', '/pages-demo')).json.plugin.status, 'needs-setup')
  // The token is used up.
  assert.equal((await p.hx(`${base()}/_install`, 'POST', { token })).status, 422)

  // Settings: errors next to their fields, nothing saved; then a valid save.
  const pairs = [['title', 'hello'], ['limit', '50'], ['_bool', 'on'], ['on', 'true'], ['mode', 'safe'], ['extra', '{bad'], ['link', 'ftp://x']]
  const s = await p.hxPairs(`${base()}/pages-demo/settings`, pairs)
  assert.equal(s.status, 422, s.text)
  assert.match(s.text, /id="ps-limit-err"[^>]*>50 is above the maximum 10/)
  assert.match(s.text, /id="ps-extra-err"[^>]*>not valid JSON/)
  assert.match(s.text, /id="ps-link-err"[^>]*>&#34;ftp:\/\/x&#34; is not an http or https URL/)
  assert.match(s.text, /value="50"/, 'the typed value stays in the field')
  let d = (await api('GET', '/pages-demo')).json
  assert.equal(d.settings.find((x) => x.key === 'limit').value, 5)
  const ok = await p.hxPairs(`${base()}/pages-demo/settings`, [['title', 'hi there'], ['limit', '7'], ['_bool', 'on'], ['mode', 'fast'],
    ['extra', '{"a": [1, 2]}'], ['link', 'https://example.com/x']])
  assert.equal(ok.status, 200, ok.text)
  d = (await api('GET', '/pages-demo')).json
  const val = Object.fromEntries(d.settings.map((x) => [x.key, x.value]))
  assert.deepEqual(val, { title: 'hi there', limit: 7, on: false, mode: 'fast', extra: { a: [1, 2] }, link: 'https://example.com/x' })
  assert.equal(q(`select value from plugin_pages_demo._settings where key = 'limit'`), '7')
  // Reset one field to its default.
  const rs = await p.hx(`${base()}/pages-demo/settings/_reset?key=limit`, 'POST', {})
  assert.equal(rs.status, 200)
  assert.equal((await api('GET', '/pages-demo')).json.settings.find((x) => x.key === 'limit').value, 5)

  // Secrets: an empty value is refused in place; a value finishes the setup.
  const empty = await p.hx(`${base()}/pages-demo/secrets`, 'POST', { key: 'API_KEY', value: '' })
  assert.match(text(empty.text), /Enter a value/)
  const set = await p.hx(`${base()}/pages-demo/secrets`, 'POST', { key: 'API_KEY', value: 'k-1' })
  assert.equal(set.status, 200)
  assert.equal((await api('GET', '/pages-demo')).json.plugin.status, 'installed')
  const ov = await p.html(`${base()}/pages-demo`)
  assert.doesNotMatch(text(ov.text), /Setup is not finished/)
  // The sidebar has an entry per page of the plugin.
  assert.match(ov.text, new RegExp(`href="${base()}/pages-demo/pages/overview"`))
  assert.match(ov.text, new RegExp(`href="${base()}/pages-demo/pages/guarded"`))
})

test('declarative pages render stats and tables from SQL and escape hostile content', async () => {
  const r = await p.html(`${base()}/pages-demo/pages/overview`)
  assert.equal(r.status, 200)
  const t = text(r.text)
  assert.match(t, /ITEMS|Items/)
  assert.match(t, /Items 4 Total 1,234,627/)
  assert.match(t, /1 <script>alert\(1\)<\/script> 10/)
  assert.match(t, /Rows 1-2/)
  noMarkup(r.text, 'page')
  assert.match(r.text, /&lt;script&gt;alert\(1\)&lt;\/script&gt;/)
  assert.match(r.text, /&#34;&gt;&lt;img src=x onerror=alert\(1\)&gt;/)
  assert.match(r.text, /<a href="https:\/\/example.com\/docs" rel="noopener noreferrer" target="_blank">docs<\/a>/)
  assert.match(r.text, /bad \(javascript:alert\(1\)\)/)
  assert.match(r.text, /class="banner pl-alert warn"/)
  // Paging and sort reload only the blocks.
  const pg = await p.hx(`${base()}/pages-demo/pages/overview?p1=2&s1=n&d1=1&embed=1`)
  assert.equal(pg.status, 200)
  assert.match(pg.text, /^<div id="pl-blocks-overview"/)
  assert.match(text(pg.text), /2 "><img src=x onerror=alert\(2\)> 20 1 <script>alert\(1\)<\/script> 10/)
  assert.match(pg.text, /aria-sort="descending"/)
  noMarkup(pg.text, 'paged blocks')
  // The overview of the plugin loads its pages.
  const ov = await p.html(`${base()}/pages-demo`)
  assert.match(ov.text, /hx-get="[^"]*\/pages-demo\/pages\/overview\?embed=1"/)
  // Writes, several statements and ungranted reads are refused per block; the rest still runs.
  const g = await p.html(`${base()}/pages-demo/pages/guarded`)
  const gt = text(g.text)
  assert.match(gt, /INSERT is not allowed/)
  assert.match(gt, /read-only transaction/)
  assert.match(gt, /exactly one statement/)
  assert.match(gt, /permission denied for schema auth/)
  assert.match(gt, /STILL|Still/)
  assert.equal(q('select count(*) from plugin_pages_demo.items'), '4', 'nothing was written')
  // The API answer is the block JSON; a read-only token may ask for it.
  const a = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/plugins/pages-demo/pages/overview`, {
    method: 'POST', headers: { authorization: `Bearer ${roToken}` },
  })
  assert.equal(a.status, 200)
  const j = await a.json()
  assert.equal(j.ui, 1)
  assert.deepEqual(j.blocks.map((b) => b.type), ['stats', 'table', 'markdown', 'alert'])
  assert.equal(j.blocks[0].items[0].value, 4)
  assert.equal(j.blocks[1].has_more, true)
})

test('an update with new permissions is blocked until approved; catalog updates show a marker', async () => {
  const v11 = variant('pages-demo', [['version: 1.0.0', 'version: 1.1.0'], ['permissions: []', 'permissions: ["read:auth.users(id)"]']])
  fs.writeFileSync(path.join(v11, 'sql', '002_more.sql'), "insert into items (id, label, n) values (5, 'five', 5);\n")
  const rv = await upload(`${base()}/pages-demo/_update-upload`, tarOf(v11))
  assert.equal(rv.status, 200, rv.text)
  const t = text(rv.text)
  assert.match(t, /Version 1\.0\.0 → 1\.1\.0/)
  assert.match(t, /The new version asks for more permissions/)
  assert.match(t, /Read user ids read:auth\.users\(id\)/)
  assert.match(t, /sql\/002_more\.sql/)
  assert.match(rv.text, /name="approve" value="1"/)
  const token = rv.text.match(/name="token" value="([0-9a-f]+)"/)[1]
  const no = await p.hx(`${base()}/pages-demo/_update`, 'POST', { token })
  assert.equal(no.status, 422)
  assert.match(text(no.text), /was not updated.*asks for more permissions.*Approve new permissions/)
  assert.equal((await api('GET', '/pages-demo')).json.plugin.version, '1.0.0')
  const yes = await p.hx(`${base()}/pages-demo/_update`, 'POST', { token, approve: '1' })
  assert.equal(yes.status, 204, yes.text)
  assert.equal(yes.headers.get('hx-redirect'), `${base()}/pages-demo`)
  assert.equal((await api('GET', '/pages-demo')).json.plugin.version, '1.1.0')
  assert.equal(q('select count(*) from plugin_pages_demo.items'), '5')

  // A newer version in the catalog: marker in the list, review and update from the catalog.
  const v12 = variant('pages-demo', [['version: 1.0.0', 'version: 1.2.0'], ['permissions: []', 'permissions: ["read:auth.users(id)"]']])
  fs.writeFileSync(path.join(v12, 'sql', '002_more.sql'), "insert into items (id, label, n) values (5, 'five', 5);\n")
  toCatalog(v12, 'pages-demo')
  const l = await p.html(base())
  assert.match(text(l.text), /1\.1\.0 update 1\.2\.0/)
  const dz = await p.html(`${base()}/pages-demo/danger`)
  assert.match(text(dz.text), /Review update to 1\.2\.0/)
  const cr = await p.region(`${base()}/pages-demo/_update?version=1.2.0`, 'pl-update-review')
  assert.equal(cr.status, 200, cr.text)
  assert.match(text(cr.text), /Version 1\.1\.0 → 1\.2\.0.*No new permissions/)
  const up = await p.hx(`${base()}/pages-demo/_update`, 'POST', { version: '1.2.0' })
  assert.equal(up.status, 204, up.text)
  assert.equal((await api('GET', '/pages-demo')).json.plugin.version, '1.2.0')
  toCatalog(path.join(FIXTURES, 'pages-demo'), 'pages-demo')
})

test('disable and enable from the Danger zone', async () => {
  let r = await p.hx(`${base()}/pages-demo/_disable`, 'POST', {})
  assert.equal(r.status, 200)
  assert.match(JSON.parse(r.headers.get('hx-trigger')).showToast.value, /is disabled/)
  assert.match(text(r.text), /Enable the plugin/)
  assert.equal((await api('GET', '/pages-demo')).json.plugin.status, 'disabled')
  r = await p.hx(`${base()}/pages-demo/_enable`, 'POST', {})
  assert.equal(r.status, 200)
  assert.equal((await api('GET', '/pages-demo')).json.plugin.status, 'installed')
})

test('uninstall needs the typed id; keep data, then remove the kept data', async () => {
  const dlg = await p.hx(`${base()}/pages-demo/_uninstall`)
  assert.match(dlg.text, /data-confirm="pages-demo"/)
  assert.match(text(dlg.text), /Keep data.*Remove data.*A backup of the project is taken/)
  let r = await p.hx(`${base()}/pages-demo/_uninstall`, 'POST', { data: 'keep', confirm: 'pages' })
  assert.equal(r.status, 422)
  assert.match(text(r.text), /Type the plugin id pages-demo/)
  assert.equal((await api('GET', '/pages-demo')).json.plugin.status, 'installed')
  r = await p.hx(`${base()}/pages-demo/_uninstall`, 'POST', { data: 'keep', confirm: 'pages-demo' })
  assert.equal(r.status, 204, r.text)
  assert.equal(r.headers.get('hx-redirect'), base())
  assert.equal((await api('GET', '/pages-demo')).json.plugin.status, 'orphaned')
  assert.equal(q('select count(*) from plugin_pages_demo.items'), '5', 'the data is kept')
  const ov = await p.html(`${base()}/pages-demo`)
  assert.match(text(ov.text), /uninstalled; its data is kept/)
  const odlg = await p.hx(`${base()}/pages-demo/_uninstall`)
  assert.match(text(odlg.text), /Remove the data of pages-demo/)
  r = await p.hx(`${base()}/pages-demo/_uninstall`, 'POST', { data: 'remove', orphaned: '1', confirm: 'pages-demo' })
  assert.equal(r.status, 204, r.text)
  assert.equal((await api('GET', '/pages-demo')).status, 404)
  assert.equal(q(`select count(*) from pg_namespace where nspname = 'plugin_pages_demo'`), '0')
})
