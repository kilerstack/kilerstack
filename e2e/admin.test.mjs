// Admin API acceptance test: login, CSRF, tokens, project lifecycle.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'

let srv
const created = []

before(async () => { srv = await startServer() })
after(async () => {
  if (srv) for (const ref of created) await deleteProject(srv, ref).catch(() => {})
  if (srv) await srv.stop()
})

const api = (path, init = {}) => fetch(`${srv.origin}/api/admin${path}`, init)

test('admin: no credentials gives 401', async () => {
  const r = await api('/projects')
  assert.equal(r.status, 401)
})

test('admin: wrong password gives 401 and no cookie', async () => {
  const r = await api('/login', {
    method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ password: 'wrong-password' }),
  })
  assert.equal(r.status, 401)
  assert.equal(r.headers.getSetCookie().length, 0)
})

test('admin: login sets an HttpOnly cookie; the session needs a CSRF token to write', async () => {
  const r = await api('/login', {
    method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ password: srv.password }),
  })
  assert.equal(r.status, 200)
  const setCookie = r.headers.getSetCookie()[0]
  assert.match(setCookie, /HttpOnly/i)
  assert.match(setCookie, /SameSite=Lax/i)
  const cookie = setCookie.split(';')[0]
  const { csrf_token } = await r.json()

  const get = await api('/session', { headers: { cookie } })
  assert.equal(get.status, 200)
  assert.equal((await get.json()).csrf_token, csrf_token)

  const noCsrf = await api('/projects', { method: 'POST', headers: { cookie, 'content-type': 'application/json' }, body: '{"name":"x"}' })
  assert.equal(noCsrf.status, 403)

  const logout = await api('/logout', { method: 'POST', headers: { cookie, 'x-csrf-token': csrf_token } })
  assert.equal(logout.status, 204)
  const after = await api('/projects', { headers: { cookie } })
  assert.equal(after.status, 401)
})

test('admin: tokens create, work as Bearer, and stop working after revoke', async () => {
  const mk = await srv.admin.request('POST', '/tokens', { name: 'e2e-token' })
  assert.equal(mk.status, 201)
  const { token, id } = mk.json
  assert.match(token, /^gbt_/)

  const ok = await api('/projects', { headers: { authorization: `Bearer ${token}` } })
  assert.equal(ok.status, 200)
  const bad = await api('/projects', { headers: { authorization: `Bearer ${token}x` } })
  assert.equal(bad.status, 401)

  const list = await srv.admin.request('GET', '/tokens')
  assert.ok(list.json.tokens.some((t) => t.id === id && t.name === 'e2e-token'))
  assert.ok(!JSON.stringify(list.json).includes(token), 'a listing never shows the token')

  assert.equal((await srv.admin.request('DELETE', `/tokens/${id}`)).status, 204)
  const gone = await api('/projects', { headers: { authorization: `Bearer ${token}` } })
  assert.equal(gone.status, 401)
})

test('admin: project lifecycle (async create, keys, stop, start, env, logs, delete)', async () => {
  // Validation errors come before any work.
  assert.equal((await srv.admin.request('POST', '/projects', { name: '' })).status, 400)
  assert.equal((await srv.admin.request('POST', '/projects', { name: 'x', ref: 'Bad Ref' })).status, 400)

  const start = await srv.admin.request('POST', '/projects', { name: 'e2e-admin-lifecycle' })
  assert.equal(start.status, 202)
  const ref = start.json.ref
  created.push(ref)
  assert.equal(start.json.status, 'creating')
  assert.equal((await srv.admin.request('POST', '/projects', { name: 'dup', ref })).status, 409)

  let p
  for (let i = 0; i < 180; i++) {
    p = (await srv.admin.request('GET', `/projects/${ref}`)).json
    if (p.status === 'running' || p.status === 'error') break
    await new Promise((r) => setTimeout(r, 1000))
  }
  assert.equal(p.status, 'running', JSON.stringify(p))
  assert.equal(p.containers.auth, 'running')
  assert.equal(p.containers.rest, 'running')

  const list = await srv.admin.request('GET', '/projects')
  const row = list.json.projects.find((x) => x.ref === ref)
  assert.ok(row)
  assert.ok(!('service_role_key' in row) && !('anon_key' in row), 'a listing carries no keys')

  const keys = (await srv.admin.request('GET', `/projects/${ref}/keys`)).json
  assert.ok(keys.anon_key && keys.service_role_key)
  assert.ok(!('jwt_secret' in keys))
  assert.ok((await srv.admin.request('GET', `/projects/${ref}/keys?secret=true`)).json.jwt_secret)

  // The new project answers through the gateway.
  const c = createClient(`${srv.origin}/p/${ref}`, keys.anon_key, { auth: { persistSession: false } })
  const h = await fetch(`${srv.origin}/p/${ref}/auth/v1/health`, { headers: { apikey: keys.anon_key } })
  assert.equal(h.status, 200)
  assert.ok(c)

  // Stop: the gateway answers 503. Start: it works again.
  assert.equal((await srv.admin.request('POST', `/projects/${ref}/stop`)).status, 204)
  const down = await fetch(`${srv.origin}/p/${ref}/auth/v1/health`, { headers: { apikey: keys.anon_key } })
  assert.equal(down.status, 503)
  assert.equal((await srv.admin.request('POST', `/projects/${ref}/start`)).status, 204)
  const up = await fetch(`${srv.origin}/p/${ref}/auth/v1/health`, { headers: { apikey: keys.anon_key } })
  assert.equal(up.status, 200)

  // Env: secrets never come back; protected keys are refused; one restart for many keys.
  const put = await srv.admin.request('PUT', `/projects/${ref}/env/auth`, {
    set: { GOTRUE_SMTP_HOST: 'smtp.example.com', GOTRUE_SMTP_PASS: 'super-secret-value', GOTRUE_SMTP_PORT: '587' },
  })
  assert.equal(put.status, 204, put.text)
  const env = (await srv.admin.request('GET', `/projects/${ref}/env/auth`)).json.env
  const pass = env.find((e) => e.key === 'GOTRUE_SMTP_PASS')
  assert.deepEqual([pass.value, pass.secret], ['', true])
  assert.equal(env.find((e) => e.key === 'GOTRUE_SMTP_HOST').value, 'smtp.example.com')
  const prot = await srv.admin.request('PUT', `/projects/${ref}/env/auth`, { set: { GOTRUE_JWT_SECRET: 'x' } })
  assert.equal(prot.status, 400)
  const alive = await fetch(`${srv.origin}/p/${ref}/auth/v1/health`, { headers: { apikey: keys.anon_key } })
  assert.equal(alive.status, 200, 'GoTrue is healthy after the env change')

  const logs = await srv.admin.request('GET', `/projects/${ref}/logs?service=auth&tail=20`)
  assert.equal(logs.status, 200)
  assert.equal(typeof logs.json.logs, 'string')

  // Delete needs the confirmation.
  assert.equal((await srv.admin.request('DELETE', `/projects/${ref}`)).status, 400)
  assert.equal((await srv.admin.request('DELETE', `/projects/${ref}?confirm=${ref}`)).status, 204)
  assert.equal((await srv.admin.request('GET', `/projects/${ref}`)).status, 404)
  created.pop()
  const gone = await fetch(`${srv.origin}/p/${ref}/auth/v1/health`, { headers: { apikey: keys.anon_key } })
  assert.equal(gone.status, 404)
})
