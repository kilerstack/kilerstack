// REST + Auth acceptance test: real supabase-js against a real kilerstack server.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import http from 'node:http'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject, psqlReload } from './helpers/server.mjs'
import { HOST, PORT, BASE_DOMAIN } from './helpers/env.mjs'

const opts = { auth: { persistSession: false, autoRefreshToken: false } }
const password = 'Passw0rd!e2e-1'
const stamp = Date.now()

let srv, proj, anon, service

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-rest-auth-${stamp}`)
  anon = createClient(proj.url, proj.anonKey, opts)
  service = createClient(proj.url, proj.serviceKey, opts)
  await psqlReload(proj.ref, `
    create table public.notes (
      id bigint generated always as identity primary key,
      owner uuid not null default auth.uid(),
      body text not null
    );
    alter table public.notes enable row level security;
    grant select on public.notes to anon;
    grant select, insert, update, delete on public.notes to authenticated;
    create policy notes_select on public.notes for select using (owner = auth.uid());
    create policy notes_insert on public.notes for insert with check (owner = auth.uid());
    create function public.add_one(x int) returns int language sql as $$ select x + 1 $$;
    create function public.whoami() returns uuid language sql stable as $$ select auth.uid() $$;
    grant execute on function public.add_one(int), public.whoami() to anon, authenticated;
  `)
})

after(async () => {
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

const emailA = `a-${stamp}@example.com`
const emailB = `b-${stamp}@example.com`
let userA, sessionA, userB

test('gateway: no apikey gives 401 with a hint', async () => {
  const r = await fetch(`${proj.url}/rest/v1/notes`)
  assert.equal(r.status, 401)
  const j = await r.json()
  assert.match(j.message, /No API key/)
})

test('gateway: wrong apikey gives 401', async () => {
  const r = await fetch(`${proj.url}/rest/v1/notes`, { headers: { apikey: `${proj.anonKey}x` } })
  assert.equal(r.status, 401)
})

test('gateway: key of another secret gives 401', async () => {
  const r = await fetch(`${proj.url}/rest/v1/notes`, {
    headers: { apikey: 'eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJyb2xlIjoiYW5vbiJ9.AAAA' }, // gitleaks:allow (fake token, bad signature)
  })
  assert.equal(r.status, 401)
})

test('gateway: unknown project gives 404, storage gives 501 until it exists', async () => {
  const r1 = await fetch(`${srv.origin}/p/nosuchproject/rest/v1/`, { headers: { apikey: proj.anonKey } })
  assert.equal(r1.status, 404)
  const r2 = await fetch(`${proj.url}/storage/v1/bucket`, { headers: { apikey: proj.anonKey } })
  assert.ok([501, 401, 200].includes(r2.status), `storage status ${r2.status}`)
})

test('gateway: CORS preflight is answered by the gateway', async () => {
  const r = await fetch(`${proj.url}/rest/v1/notes`, {
    method: 'OPTIONS',
    headers: {
      origin: 'https://app.example.com',
      'access-control-request-method': 'POST',
      'access-control-request-headers': 'authorization, apikey, content-type, x-custom',
    },
  })
  assert.equal(r.status, 204)
  assert.equal(r.headers.get('access-control-allow-origin'), '*')
  const allow = r.headers.get('access-control-allow-headers')
  for (const h of ['apikey', 'authorization', 'content-type', 'x-custom']) assert.ok(allow.includes(h), h)
  assert.match(r.headers.get('access-control-allow-methods'), /POST/)
})

test('gateway: upstream CORS headers are replaced, not duplicated', async () => {
  const r = await fetch(`${proj.url}/rest/v1/notes`, {
    headers: { apikey: proj.anonKey, origin: 'https://app.example.com' },
  })
  assert.equal(r.status, 200)
  assert.equal(r.headers.get('access-control-allow-origin'), '*') // a duplicate would read "*, *"
  assert.match(r.headers.get('access-control-expose-headers'), /Content-Range/i)
})

test('gateway: apikey as query parameter is accepted and not passed to PostgREST', async () => {
  const r = await fetch(`${proj.url}/rest/v1/notes?apikey=${proj.anonKey}&select=id`)
  assert.equal(r.status, 200)
  assert.deepEqual(await r.json(), [])
})

test('auth: signUp returns a user and a session', async () => {
  // A fresh client: supabase-js keeps the session of signUp and would use it as the caller.
  const { data, error } = await createClient(proj.url, proj.anonKey, opts).auth.signUp({ email: emailA, password })
  assert.equal(error, null)
  assert.equal(data.user.email, emailA)
  assert.ok(data.session?.access_token, 'autoconfirm gives a session')
  userA = data.user
})

test('auth: signInWithPassword and getUser', async () => {
  const c = createClient(proj.url, proj.anonKey, opts)
  const { data, error } = await c.auth.signInWithPassword({ email: emailA, password })
  assert.equal(error, null)
  assert.ok(data.session.access_token)
  sessionA = data.session
  const got = await c.auth.getUser()
  assert.equal(got.error, null)
  assert.equal(got.data.user.id, userA.id)
  assert.equal(got.data.user.email, emailA)
})

test('auth: wrong password gives an error', async () => {
  const { data, error } = await createClient(proj.url, proj.anonKey, opts)
    .auth.signInWithPassword({ email: emailA, password: 'not-the-password' })
  assert.equal(data.session, null)
  assert.match(error.message, /invalid/i)
})

test('auth: refreshSession works', async () => {
  const c = createClient(proj.url, proj.anonKey, opts)
  await c.auth.setSession({ access_token: sessionA.access_token, refresh_token: sessionA.refresh_token })
  const { data, error } = await c.auth.refreshSession()
  assert.equal(error, null)
  assert.ok(data.session.access_token)
})

function authed(token) {
  return createClient(proj.url, proj.anonKey, { ...opts, global: { headers: { Authorization: `Bearer ${token}` } } })
}

test('rest: RLS insert and select; anon sees nothing', async () => {
  const a = authed(sessionA.access_token)
  const ins = await a.from('notes').insert({ body: 'hello' }).select()
  assert.equal(ins.error, null)
  assert.equal(ins.data.length, 1)
  assert.equal(ins.data[0].owner, userA.id)

  const own = await a.from('notes').select('id, body')
  assert.equal(own.error, null)
  assert.deepEqual(own.data.map((n) => n.body), ['hello'])

  const anonRead = await anon.from('notes').select('*')
  assert.equal(anonRead.error, null)
  assert.deepEqual(anonRead.data, [])

  const anonWrite = await anon.from('notes').insert({ body: 'nope' })
  assert.ok(anonWrite.error, 'anon cannot insert')
})

test('rest: a second user does not see the first user rows', async () => {
  const { data } = await createClient(proj.url, proj.anonKey, opts).auth.signUp({ email: emailB, password })
  userB = data.user
  const b = authed(data.session.access_token)
  const r = await b.from('notes').select('*')
  assert.equal(r.error, null)
  assert.deepEqual(r.data, [])
})

test('rest: count is readable (Content-Range passes the gateway)', async () => {
  const a = authed(sessionA.access_token)
  const r = await a.from('notes').select('*', { count: 'exact', head: true })
  assert.equal(r.error, null)
  assert.equal(r.count, 1)
})

test('rest: filter, order and limit reach PostgREST unchanged', async () => {
  const a = authed(sessionA.access_token)
  await a.from('notes').insert([{ body: 'b' }, { body: 'c' }])
  const r = await a.from('notes').select('body').in('body', ['b', 'c', 'hello']).order('body', { ascending: false }).limit(2)
  assert.equal(r.error, null)
  assert.deepEqual(r.data.map((x) => x.body), ['hello', 'c'])
})

test('rest: rpc', async () => {
  const sum = await anon.rpc('add_one', { x: 41 })
  assert.equal(sum.error, null)
  assert.equal(sum.data, 42)
  const who = await authed(sessionA.access_token).rpc('whoami')
  assert.equal(who.error, null)
  assert.equal(who.data, userA.id)
  const nobody = await anon.rpc('whoami')
  assert.equal(nobody.data, null)
})

test('auth: service_role admin.listUsers, createUser, deleteUser', async () => {
  const list = await service.auth.admin.listUsers()
  assert.equal(list.error, null)
  const emails = list.data.users.map((u) => u.email)
  assert.ok(emails.includes(emailA) && emails.includes(emailB))

  const created = await service.auth.admin.createUser({ email: `c-${stamp}@example.com`, password, email_confirm: true })
  assert.equal(created.error, null)
  const del = await service.auth.admin.deleteUser(created.data.user.id)
  assert.equal(del.error, null)
})

test('auth: anon key cannot use the admin API', async () => {
  const r = await anon.auth.admin.listUsers()
  assert.ok(r.error, 'anon is refused')
})

test('auth: signOut invalidates the refresh token', async () => {
  const c = createClient(proj.url, proj.anonKey, opts)
  const { data } = await c.auth.signInWithPassword({ email: emailB, password })
  await c.auth.signOut()
  const c2 = createClient(proj.url, proj.anonKey, opts)
  await c2.auth.setSession({ access_token: data.session.access_token, refresh_token: data.session.refresh_token })
  const r = await c2.auth.refreshSession()
  assert.ok(r.error, 'refresh token is revoked')
})

test('auth: /auth/v1/verify needs no apikey (reaches GoTrue)', async () => {
  const r = await fetch(`${proj.url}/auth/v1/verify?token=x&type=signup&redirect_to=http://localhost`, { redirect: 'manual' })
  assert.notEqual(r.status, 401, 'the gateway must not demand an apikey here')
  assert.notEqual(r.status, 502)
})

// ---- host mode: same server, Host header <ref>.<base domain> ----

function hostRequest(host, path, headers = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request({ host: HOST, port: PORT, path, method: 'GET', headers: { ...headers, host } }, (res) => {
      let body = ''
      res.on('data', (d) => { body += d })
      res.on('end', () => resolve({ status: res.statusCode, body }))
    })
    req.on('error', reject)
    req.end()
  })
}

test('host mode: <ref>.<base domain> reaches REST and Auth', async () => {
  const host = `${proj.ref}.${BASE_DOMAIN}:${PORT}`
  const rest = await hostRequest(host, '/rest/v1/notes?select=id', { apikey: proj.anonKey })
  assert.equal(rest.status, 200)
  assert.equal(rest.body.trim(), '[]')
  const health = await hostRequest(host, '/auth/v1/health', { apikey: proj.anonKey })
  assert.equal(health.status, 200)
  const noKey = await hostRequest(host, '/rest/v1/notes')
  assert.equal(noKey.status, 401)
})

test('host mode: a project host never reaches the admin API', async () => {
  const r = await hostRequest(`${proj.ref}.${BASE_DOMAIN}:${PORT}`, '/api/admin/projects')
  assert.equal(r.status, 404)
})

test('host mode: unknown project host gives 404', async () => {
  const r = await hostRequest(`nosuchproject.${BASE_DOMAIN}:${PORT}`, '/rest/v1/', { apikey: proj.anonKey })
  assert.equal(r.status, 404)
})

test('host mode: supabase-js with a Host-rewriting fetch', async () => {
  const host = `${proj.ref}.${BASE_DOMAIN}:${PORT}`
  const hostFetch = (url, init = {}) => {
    const u = new URL(url)
    const headers = new Headers(init.headers)
    return new Promise((resolve, reject) => {
      const h = {}
      headers.forEach((v, k) => { h[k] = v })
      const req = http.request({ host: HOST, port: PORT, path: u.pathname + u.search, method: init.method || 'GET', headers: { ...h, host } }, (res) => {
        const chunks = []
        res.on('data', (d) => chunks.push(d))
        res.on('end', () => resolve(new Response(Buffer.concat(chunks), {
          status: res.statusCode,
          headers: Object.entries(res.headers).flatMap(([k, v]) => (Array.isArray(v) ? v.map((x) => [k, x]) : [[k, v]])),
        })))
      })
      req.on('error', reject)
      req.end(init.body)
    })
  }
  const c = createClient(`http://${host}`, proj.anonKey, { ...opts, global: { fetch: hostFetch } })
  const { data, error } = await c.auth.signInWithPassword({ email: emailA, password })
  assert.equal(error, null)
  assert.ok(data.session.access_token)
  const r = await c.rpc('add_one', { x: 1 })
  assert.equal(r.data, 2)
})
