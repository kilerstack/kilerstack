// Scoped admin tokens: a read-only token and a token for one project. The server
// enforces both, so an agent with the token cannot get around them (MCP --read-only
// alone is a client-side check).
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { startServer, createProject, deleteProject, psql } from './helpers/server.mjs'

let srv, a, b, ro, one

async function call(token, method, p, body) {
  const res = await fetch(`${srv.origin}/api/admin${p}`, {
    method,
    headers: { authorization: `Bearer ${token}`, 'content-type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  const text = await res.text()
  let json = null
  try { json = JSON.parse(text) } catch {}
  return { status: res.status, json, text }
}

async function sql(token, ref, text) {
  const r = await call(token, 'POST', `/projects/${ref}/sql/exec`, { sql: text })
  assert.equal(r.status, 200, r.text)
  return r.json.statements.at(-1)
}

before(async () => {
  srv = await startServer()
  a = await createProject(srv, `e2e-scope-a-${Date.now()}`)
  b = await createProject(srv, `e2e-scope-b-${Date.now()}`)
  psql(a.ref, "create table public.scope_notes(v text); alter table public.scope_notes enable row level security; insert into public.scope_notes values ('a-note');")
  const r1 = await srv.admin.request('POST', '/tokens', { name: 'e2e-ro', read_only: true })
  assert.equal(r1.status, 201, r1.text)
  assert.equal(r1.json.read_only, true)
  ro = r1.json.token
  const r2 = await srv.admin.request('POST', '/tokens', { name: 'e2e-one', projects: [a.ref] })
  assert.equal(r2.status, 201, r2.text)
  one = r2.json.token
  const bad = await srv.admin.request('POST', '/tokens', { name: 'e2e-bad', projects: ['nosuchproject'] })
  assert.equal(bad.status, 400, 'a token for an unknown project is refused')
})

after(async () => {
  const list = await srv.admin.request('GET', '/tokens')
  for (const t of list.json?.tokens ?? []) if (t.name.startsWith('e2e-')) await srv.admin.request('DELETE', `/tokens/${t.id}`)
  if (a) await deleteProject(srv, a.ref)
  if (b) await deleteProject(srv, b.ref)
  await srv.stop()
})

test('read-only token: reads everything (RLS bypassed), writes nothing', async () => {
  const r = await sql(ro, a.ref, 'select v from public.scope_notes')
  assert.equal(r.error, undefined, JSON.stringify(r))
  assert.deepEqual(r.rows, [['a-note']])
  for (const [text, msg] of [
    ["insert into public.scope_notes values ('x')", /read-only transaction/],
    ['set transaction read write', /before any query/],
    ['commit', /cannot end or control the transaction/],
    ["select set_config('session_authorization', 'supabase_admin', false)", /permission denied/],
    ["copy (select 1) to program 'id'", /permission denied/],
    ['set role postgres', /permission denied/],
  ]) {
    const s = await sql(ro, a.ref, text)
    assert.ok(s.error, `${text} must fail`)
    assert.match(s.error.message, msg, text)
  }
  assert.equal(psql(a.ref, 'select count(*) from public.scope_notes').trim(), '1', 'nothing was written')
})

test('read-only token: no secrets, no writes over HTTP', async () => {
  for (const [m, p] of [
    ['GET', `/projects/${a.ref}/keys`],
    ['GET', `/projects/${a.ref}/env/functions`],
    ['GET', `/projects/${a.ref}/functions/secrets`],
    ['GET', '/tokens'],
    ['POST', '/tokens'],
    ['POST', `/projects/${a.ref}/sql/run`],
    ['DELETE', `/projects/${a.ref}`],
  ]) {
    const r = await call(ro, m, p, m === 'GET' ? undefined : { name: 'x', sql: 'select 1' })
    assert.equal(r.status, 403, `${m} ${p}: ${r.text}`)
  }
  const list = await call(ro, 'GET', '/projects')
  assert.equal(list.status, 200, list.text)
})

test('project token: its own project only, no instance-wide routes', async () => {
  const own = await call(one, 'GET', `/projects/${a.ref}`)
  assert.equal(own.status, 200, own.text)
  const s = await sql(one, a.ref, 'select current_user')
  assert.deepEqual(s.rows, [['postgres']], 'full rights inside its project')
  for (const [m, p] of [
    ['GET', `/projects/${b.ref}`],
    ['POST', `/projects/${b.ref}/sql/exec`],
    ['POST', '/projects'],
    ['GET', '/backups'],
    ['GET', '/tokens'],
    ['POST', '/tokens'],
  ]) {
    const r = await call(one, m, p, m === 'GET' ? undefined : { name: 'x', sql: 'select 1' })
    assert.equal(r.status, 403, `${m} ${p}: ${r.text}`)
  }
  const list = await call(one, 'GET', '/projects')
  assert.deepEqual(list.json.projects.map((p) => p.ref), [a.ref], 'the list holds only its project')
})
