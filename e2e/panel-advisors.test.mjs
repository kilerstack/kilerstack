// Advisors, Query Performance, Logs and Realtime screens of the panel.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { startServer, createProject, deleteProject, psql } from './helpers/server.mjs'
import { panelSession, until } from './helpers/panel.mjs'

let srv, proj, s, adv, rt

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, 'advscreens')
  s = await panelSession(srv)
  adv = `/projects/${proj.ref}/advisors`
  rt = `/projects/${proj.ref}/realtime`
  psql(proj.ref, `
    create table public.leaky(id int primary key, secret text);
    create table public.locked(id int primary key);
    alter table public.locked enable row level security;
    create table public.parent(id int primary key);
    create table public.child(id int primary key, parent_id int references public.parent(id));
    create function public.definer_fn() returns int language sql security definer as $$ select 1 $$;
    create table public.guarded(id int primary key, owner uuid);
    alter table public.guarded enable row level security;
    create policy "wide open" on public.guarded for insert with check (true);
    create policy "slow" on public.guarded for select using (owner = auth.uid());`)
})

after(async () => {
  if (proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

test('security advisor catches the table that was left open', async () => {
  const r = await s.html(`${adv}/security`)
  assert.equal(r.status, 200)
  assert.match(r.text, /Security Advisor/)
  assert.match(r.text, /RLS Disabled in Public/)
  assert.match(r.text, /public\.leaky/)
  assert.doesNotMatch(r.text, /public\.locked<\/td>/) // RLS on: not an error
  // counters on the tabs
  assert.match(r.text, /3? ?errors?<\/span>|\d+ errors?/)
  // detail panel with the fix SQL
  const id = encodeURIComponent('rls_disabled_in_public:public.leaky')
  const d = await s.region(`${adv}/security?level=error&id=${id}`, 'adv-region')
  assert.match(d.text, /alter table public\.leaky enable row level security;/)
  assert.match(d.text, /How to fix/)
  assert.match(d.text, /SECURITY/i)
  // the other kinds of finding
  const warn = await s.html(`${adv}/security?level=warn`)
  assert.match(warn.text, /Public Can Execute SECURITY DEFINER Function/)
  assert.match(warn.text, /RLS Policy Always True/)
  const info = await s.html(`${adv}/security?level=info`)
  assert.match(info.text, /RLS Enabled, No Policy/)
  assert.match(info.text, /public\.locked/)
})

test('fixing the table clears the finding after a rerun', async () => {
  psql(proj.ref, 'alter table public.leaky enable row level security;')
  const r = await s.html(`${adv}/security?level=error`)
  assert.doesNotMatch(r.text, /public\.leaky/)
})

test('performance advisor: foreign key without index, initplan, multiple policies', async () => {
  const r = await s.html(`${adv}/performance?level=info`)
  assert.match(r.text, /Unindexed Foreign Keys/)
  assert.match(r.text, /public\.child/)
  const w = await s.html(`${adv}/performance?level=warn`)
  assert.match(w.text, /Auth RLS Initialization Plan/)
  psql(proj.ref, 'create index on public.child(parent_id);')
  const r2 = await s.html(`${adv}/performance?level=info`)
  assert.doesNotMatch(r2.text, /child_parent_id_fkey/)
  assert.doesNotMatch(r2.text, /Unindexed Foreign Keys<\/span>/)
})

test('advisor export: markdown, csv and json', async () => {
  const md = await s.html(`${adv}/security/export?format=md`)
  assert.equal(md.status, 200)
  assert.match(md.headers.get('content-type'), /markdown/)
  assert.match(md.text, /^# Security Advisor/)
  assert.match(md.text, /## Warnings/)
  const csv = await s.html(`${adv}/security/export?format=csv&download=1`)
  assert.match(csv.headers.get('content-disposition'), /attachment; filename=".*\.csv"/)
  assert.match(csv.text, /^level,rule,title,entity/)
  const js = await s.html(`${adv}/security/export?format=json`)
  assert.ok(Array.isArray(JSON.parse(js.text)))
  assert.equal((await s.html(`${adv}/nothing`)).status, 404)
})

test('query performance lists statements, sorts, filters and resets', async () => {
  psql(proj.ref, `select count(*) from public.parent; select count(*) from public.child;`)
  const r = await s.html(`${adv}/query-performance`)
  assert.equal(r.status, 200)
  assert.match(r.text, /Cache hit rate/)
  assert.match(r.text, /Time consumed/)
  assert.match(r.text, /Statements recorded/)
  const byCalls = await s.html(`${adv}/query-performance?order=calls`)
  assert.match(byCalls.text, /aria-current="true">Calls/)
  const filtered = await s.html(`${adv}/query-performance?q=${encodeURIComponent('public.child')}`)
  assert.match(filtered.text, /public\.child/)
  assert.doesNotMatch(filtered.text, /pg_available_extensions/)
  const qid = r.text.match(/[?;]id=(-?\d+)/)?.[1]
  assert.ok(qid, 'rows link to the detail panel')
  const det = await s.html(`${adv}/query-performance?id=${qid}`)
  assert.match(det.text, /Query details/)
  assert.match(det.text, /cache hit rate/)
  const dlg = await s.hx(`${adv}/query-performance/_reset`)
  assert.match(dlg.text, /Reset the query report\?/)
  const reset = await s.hx(`${adv}/query-performance/reset`, 'POST')
  assert.equal(reset.status, 204)
  const after = await s.html(`${adv}/query-performance`)
  assert.doesNotMatch(after.text, /public\.child/)
})

test('logs: collections, level and text filter, time range, detail panel', async () => {
  const base = `/projects/${proj.ref}/logs`
  for (const svc of ['db', 'auth', 'rest', 'realtime', 'functions', 'kilerstack']) {
    const r = await s.html(`${base}?service=${svc}`)
    assert.equal(r.status, 200, svc)
    assert.match(r.text, /<main id="main"/, svc)
  }
  // make sure Postgres logs something with an error level
  assert.throws(() => psql(proj.ref, `select 1/0;`))
  const all = await until(async () => {
    const r = await s.html(`${base}?service=db&range=15m&q=${encodeURIComponent('division by zero')}`)
    return /lg-row/.test(r.text) ? r : null
  }, { timeout: 20000, what: 'the error line in the Postgres log' })
  assert.match(all.text, /division by zero/)
  assert.match(all.text, /lv-badge error/)
  // level filter
  const errs = await s.region(`${base}?service=db&range=1h&level=error`, 'log-region')
  assert.match(errs.text, /lv-badge error/)
  assert.doesNotMatch(errs.text, /lv-badge info/)
  // free range, preset, custom range
  assert.match((await s.html(`${base}?service=db&range=2h`)).text, /Last 2h/)
  assert.match((await s.html(`${base}?service=db&range=24h`)).text, /Last 24 hours/)
  const from = new Date(Date.now() - 3600_000).toISOString(), to = new Date().toISOString()
  assert.match((await s.html(`${base}?service=db&from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`)).text, /Custom range/)
  // chart on and off
  assert.match(all.text, /class="lg-chart"/)
  assert.doesNotMatch((await s.html(`${base}?service=db&chart=0`)).text, /class="lg-chart"/)
  // nothing matches: empty state
  const none = await s.html(`${base}?service=db&q=${encodeURIComponent('no-such-text-xyz-' + Date.now())}`)
  assert.match(none.text, /No results found/)
  // detail panel
  const id = all.text.match(/edit=([0-9a-f]{12})/)?.[1]
  assert.ok(id, 'rows link to the detail panel')
  const det = await s.sheet(`${base}?service=db&range=15m&q=${encodeURIComponent('division by zero')}&edit=${id}`)
  assert.match(det.text, /Log entry/)
  assert.match(det.text, /event_message/)
  const raw = await s.sheet(`${base}?service=db&range=15m&q=${encodeURIComponent('division by zero')}&edit=${id}&lt=raw`)
  assert.match(raw.text, /division by zero/)
  // download
  const dl = await s.html(`${base}/_download?service=db&range=1h`)
  assert.equal(dl.status, 200)
  assert.match(dl.headers.get('content-disposition'), /attachment/)
})

test('logs: the entries API gives levels and a histogram', async () => {
  const r = await srv.admin.request('GET', `/logs/entries?service=db&ref=${proj.ref}&since=1h&limit=5`)
  assert.equal(r.status, 200)
  assert.equal(r.json.buckets.length, 48)
  assert.ok(r.json.entries.length <= 5)
  for (const e of r.json.entries) assert.match(e.level, /^(error|warn|info|debug)$/)
  assert.equal((await srv.admin.request('GET', `/logs/entries?service=nope`)).status, 400)
})

test('logs text is escaped', async () => {
  psql(proj.ref, `do $$ begin raise warning '<script>alert(1)</script>'; end $$;`)
  const r = await until(async () => {
    const x = await s.html(`/projects/${proj.ref}/logs?service=db&range=15m&q=${encodeURIComponent('alert(1)')}`)
    return /lg-row/.test(x.text) ? x : null
  }, { timeout: 20000, what: 'the warning in the log' })
  assert.doesNotMatch(r.text, /<script>alert\(1\)<\/script>/)
  assert.match(r.text, /&lt;script&gt;alert\(1\)&lt;\/script&gt;/)
})

test('realtime settings: save limits and access, values survive a reload', async () => {
  const page = await s.html(`${rt}/settings`)
  assert.match(page.text, /Max concurrent clients/)
  assert.match(page.text, /Channel access/)
  const bad = await s.hx(`${rt}/settings`, 'POST', { _card: 'limits', max_events_per_second: 'abc' })
  assert.equal(bad.status, 422)
  const range = await s.hx(`${rt}/settings`, 'POST', { _card: 'limits', max_events_per_second: '0' })
  assert.equal(range.status, 422)
  const ok = await s.hx(`${rt}/settings`, 'POST', { _card: 'limits', max_events_per_second: '321', max_concurrent_users: '', max_joins_per_second: '', max_channels_per_client: '' })
  assert.equal(ok.status, 200, ok.text)
  const again = await s.html(`${rt}/settings`)
  assert.match(again.text, /name="max_events_per_second" value="321"/)
  const api = await srv.admin.request('GET', `/projects/${proj.ref}/realtime/settings`)
  assert.equal(api.json.settings.max_events_per_second, 321)
  assert.equal(api.json.defaults.max_events_per_second, 500)
  const acc = await s.hx(`${rt}/settings`, 'POST', { _card: 'access', public_access: '', presence: '1' })
  assert.equal(acc.status, 200)
  const api2 = await srv.admin.request('GET', `/projects/${proj.ref}/realtime/settings`)
  assert.equal(api2.json.settings.private_only, true)
  assert.equal(api2.json.settings.presence_enabled, true)
  // back to defaults: empty field removes the override
  await s.hx(`${rt}/settings`, 'POST', { _card: 'limits', max_events_per_second: '' })
  await s.hx(`${rt}/settings`, 'POST', { _card: 'access', public_access: '1' })
  const api3 = await srv.admin.request('GET', `/projects/${proj.ref}/realtime/settings`)
  assert.equal(api3.json.settings.max_events_per_second, 500)
  assert.equal(api3.json.settings.private_only, false)
})

test('realtime policies: list, create on realtime.messages, delete', async () => {
  const page = await s.html(`${rt}/policies`)
  assert.equal(page.status, 200)
  assert.match(page.text, /realtime\.messages/)
  const sheet = await s.sheet(`${rt}/policies?new=1`)
  assert.match(sheet.text, /data-policy-editor/)
  assert.match(sheet.text, /data-target="realtime"/)
  // a template of the shared editor fills the form (the page and the editor agree on template ids)
  const tpl = await s.hx(`/projects/${proj.ref}/policies/_form?template=rt-broadcast-receive&target=realtime&schema=realtime&table=messages`)
  assert.equal(tpl.status, 200)
  assert.match(tpl.text, /realtime\.messages\.extension in \(&#39;broadcast&#39;\)/)
  const bad = await s.hx(`${rt}/policies`, 'POST', { name: 'bad', command: 'SELECT', roles: 'authenticated', using: 'true); drop table public.parent; --' })
  assert.equal(bad.status, 422)
  assert.equal(psql(proj.ref, `select count(*) from pg_class where relname='parent'`).trim(), '1')
  const ok = await s.hx(`${rt}/policies`, 'POST', { name: 'read broadcasts', command: 'SELECT', roles: 'authenticated', using: `realtime.messages.extension = 'broadcast'` })
  assert.equal(ok.status, 204, ok.text)
  assert.equal(psql(proj.ref, `select count(*) from pg_policies where schemaname='realtime' and tablename='messages' and policyname='read broadcasts'`).trim(), '1')
  const list = await s.html(`${rt}/policies`)
  assert.match(list.text, /read broadcasts/)
  const del = await s.hx(`${rt}/policies/delete`, 'POST', { name: 'read broadcasts', confirm: 'read broadcasts' })
  assert.equal(del.status, 204)
  assert.equal(psql(proj.ref, `select count(*) from pg_policies where policyname='read broadcasts'`).trim(), '0')
})

test('realtime inspector: page, keys per role, and a live join through the gateway', async () => {
  const page = await s.html(`${rt}/inspector`)
  assert.match(page.text, /Start listening/)
  assert.match(page.text, /data-token-url/)
  for (const role of ['postgres', 'anon', 'authenticated']) {
    const r = await s.json(`${rt}/token`, 'POST', { role })
    assert.equal(r.status, 200, role)
    assert.ok(r.json.apikey && r.json.access_token, role)
  }
  assert.equal((await s.json(`${rt}/token`, 'POST', { role: 'root' })).status, 400)
  assert.equal((await s.json(`${rt}/token`, 'POST', { role: 'authenticated', user_id: 'not-a-uuid' })).status, 400)
  // no CSRF token: refused
  const nocsrf = await fetch(srv.origin + `${rt}/token`, { method: 'POST', headers: { cookie: s.cookie, origin: srv.origin, 'content-type': 'application/json' }, body: '{"role":"anon"}' })
  assert.equal(nocsrf.status, 403)
  // join and send a broadcast with a real WebSocket client (Node 22+ has WebSocket)
  const k = (await s.json(`${rt}/token`, 'POST', { role: 'postgres' })).json
  const url = srv.origin.replace('http', 'ws') + `/p/${proj.ref}/realtime/v1/websocket?apikey=${encodeURIComponent(k.apikey)}&vsn=1.0.0`
  const got = await new Promise((resolve, reject) => {
    const ws = new WebSocket(url)
    const t = setTimeout(() => { ws.close(); reject(new Error('no broadcast within 15 s')) }, 15000)
    ws.onerror = (e) => { clearTimeout(t); reject(new Error('websocket error')) }
    ws.onopen = () => ws.send(JSON.stringify({ topic: 'realtime:room-1', event: 'phx_join', ref: '1', join_ref: '1',
      payload: { config: { broadcast: { self: true }, presence: { key: '' } }, access_token: k.access_token } }))
    ws.onmessage = (ev) => {
      const m = JSON.parse(ev.data)
      if (m.event === 'phx_reply' && m.ref === '1') {
        assert.equal(m.payload.status, 'ok')
        ws.send(JSON.stringify({ topic: 'realtime:room-1', event: 'broadcast', ref: '2', payload: { type: 'broadcast', event: 'ping', payload: { n: 1 } } }))
      }
      if (m.event === 'broadcast') { clearTimeout(t); ws.close(); resolve(m.payload) }
    }
  })
  assert.equal(got.event, 'ping')
})
