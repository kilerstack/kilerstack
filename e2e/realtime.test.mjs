// Realtime acceptance test: real supabase-js against a real kilerstack server.
// Realtime runs as one shared multi-tenant container; every project is a tenant.
// The messages table follows orbit's usage (src/services/supabase/messages.ts):
// family members read and send messages, and a channel listens for INSERTs.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import http from 'node:http'
import { randomUUID } from 'node:crypto'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject, psql, psqlReload } from './helpers/server.mjs'
import { HOST, PORT, BASE_DOMAIN } from './helpers/env.mjs'

const opts = { auth: { persistSession: false, autoRefreshToken: false } }
const password = 'Passw0rd!e2e-rt'
const stamp = Date.now()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

let srv, proj, p2
const clients = []
const channels = []

const newClient = (key = proj.anonKey) => {
  const c = createClient(proj.url, key, opts)
  clients.push(c)
  return c
}

/** Create a user, sign in and hand the access token to the realtime socket. */
async function signedIn(label) {
  const c = newClient()
  const email = `${label}-${stamp}@example.com`
  const { data, error } = await c.auth.signUp({ email, password })
  assert.ifError(error)
  assert.ok(data.session, 'signUp returns a session (auto confirm)')
  await c.realtime.setAuth(data.session.access_token)
  return { client: c, user: data.user, token: data.session.access_token }
}

/**
 * Subscribe and wait until the server confirms. A cold tenant can answer the
 * first join with CHANNEL_ERROR while Realtime still sets the tenant up
 * (same on Supabase cloud). supabase-js rejoins by itself, so only a timeout fails.
 */
function subscribe(channel) {
  channels.push(channel)
  return new Promise((resolve, reject) => {
    let last = ''
    const t = setTimeout(() => reject(new Error(`subscribe timeout on ${channel.topic}: ${last}`)), 30000)
    channel.subscribe((status, err) => {
      if (status === 'SUBSCRIBED') { clearTimeout(t); resolve(channel) }
      if (status === 'CHANNEL_ERROR' || status === 'TIMED_OUT') last = `${status} ${err?.message ?? ''}`
    })
  })
}

/** A box that collects events and lets a test wait for the next one. */
function inbox() {
  const items = []
  const waiters = []
  return {
    items,
    push(x) {
      items.push(x)
      waiters.splice(0).forEach((w) => w())
    },
    async waitFor(pred, ms = 10000) {
      const end = Date.now() + ms
      for (;;) {
        const hit = items.find(pred)
        if (hit) return hit
        const left = end - Date.now()
        if (left <= 0) throw new Error(`timeout; got ${JSON.stringify(items)}`)
        await new Promise((r) => { waiters.push(r); setTimeout(r, left) })
      }
    },
  }
}

async function realtimeStatus() {
  const r = await srv.admin.request('GET', '/realtime')
  assert.equal(r.status, 200, r.text)
  return r.json
}

/** Slots of one project. The CDC slot is gb_rt_<ref>_ (Realtime adds a "_" + suffix). */
const slotsOf = (st, ref) => st.slots.filter((s) => s.database === `p_${ref}`)

/**
 * SUBSCRIBED can arrive before Realtime has created the replication slot and the
 * `realtime.subscription` row of a tenant that had no subscriber yet. Rows
 * written in that gap are never sent (same on Supabase cloud). Tests that need
 * the first event of a cold tenant write a probe row until one arrives.
 * `probe(i)` writes the i-th probe; `box` must receive it.
 */
async function warmUp(box, probe, match = () => true) {
  for (let i = 0; i < 25; i++) {
    probe(i)
    try { await box.waitFor(match, 1000); return } catch { /* not yet */ }
  }
  throw new Error('postgres_changes subscription did not become ready')
}

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-realtime-${stamp}`)
  // orbit-like schema: families, members, messages with RLS and the realtime publication.
  await psqlReload(proj.ref, `
    create table public.families (id uuid primary key default gen_random_uuid(), name text not null);
    create table public.family_members (
      family_id uuid not null references public.families(id) on delete cascade,
      user_id uuid not null,
      is_active boolean not null default true,
      primary key (family_id, user_id)
    );
    create table public.messages (
      id uuid primary key default gen_random_uuid(),
      family_id uuid not null references public.families(id) on delete cascade,
      sender_id uuid not null default auth.uid(),
      content text not null,
      read_by jsonb not null default '[]',
      created_at timestamptz not null default now()
    );
    alter table public.messages enable row level security;
    grant select on public.family_members to authenticated;
    grant select, insert, update on public.messages to authenticated;
    create policy "Members can read family messages" on public.messages for select using (
      exists (select 1 from public.family_members fm
        where fm.family_id = messages.family_id and fm.user_id = auth.uid() and fm.is_active));
    create policy "Members can send messages" on public.messages for insert with check (
      auth.uid() = sender_id and exists (select 1 from public.family_members fm
        where fm.family_id = messages.family_id and fm.user_id = auth.uid() and fm.is_active));
    alter publication supabase_realtime add table public.messages;
  `)
})

after(async () => {
  for (const ch of channels) { try { await ch.unsubscribe() } catch { /* ignore */ } }
  for (const c of clients) { try { await c.removeAllChannels() } catch { /* ignore */ } }
  if (srv && p2) await deleteProject(srv, p2.ref).catch(() => {})
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

const fam1 = randomUUID()
const fam2 = randomUUID()
let userA, userB, userC

test('gateway: websocket without apikey gives 401, tenant admin API is not exposed', async () => {
  const noKey = await fetch(`${proj.url}/realtime/v1/websocket`)
  assert.equal(noKey.status, 401)
  const badKey = await fetch(`${proj.url}/realtime/v1/websocket?apikey=${proj.anonKey}x`)
  assert.equal(badKey.status, 401)
  for (const path of ['/realtime/v1/api/tenants', '/realtime/v1/api/tenants/' + proj.ref, '/realtime/v1/api/ping', '/realtime/v1/nope']) {
    const r = await fetch(`${proj.url}${path}`, { headers: { apikey: proj.serviceKey } })
    assert.equal(r.status, 404, path)
  }
})

test('setup: users and family membership', async () => {
  userA = await signedIn('a')
  userB = await signedIn('b')
  userC = await signedIn('c')
  psql(proj.ref, `
    insert into public.families(id, name) values ('${fam1}', 'one'), ('${fam2}', 'two');
    insert into public.family_members(family_id, user_id) values
      ('${fam1}', '${userA.user.id}'), ('${fam1}', '${userB.user.id}'), ('${fam2}', '${userC.user.id}');
  `)
})

test('postgres_changes: family channel gets INSERTs, RLS hides other families', async () => {
  // orbit: channel(`messages:${familyId}`) with an INSERT filter on family_id.
  const inA = inbox()
  const chA = userA.client
    .channel(`messages:${fam1}`)
    .on('postgres_changes', { event: 'INSERT', schema: 'public', table: 'messages', filter: `family_id=eq.${fam1}` },
      (p) => inA.push(p.new))
  // C listens to the whole table. Without RLS it would see family one's messages.
  const inC = inbox()
  const chC = userC.client
    .channel('all-messages-c')
    .on('postgres_changes', { event: 'INSERT', schema: 'public', table: 'messages' }, (p) => inC.push(p.new))
  // An anonymous client has no SELECT grant at all.
  const anon = newClient()
  const inAnon = inbox()
  const chAnon = anon
    .channel('all-messages-anon')
    .on('postgres_changes', { event: '*', schema: 'public', table: 'messages' }, (p) => inAnon.push(p.new))
  await Promise.all([subscribe(chA), subscribe(chC), subscribe(chAnon)])
  // Probe rows (as superuser) until both real subscribers get one.
  const probeRow = (fam) => (i) => psql(proj.ref,
    `insert into public.messages(family_id, sender_id, content) values ('${fam}', '${randomUUID()}', 'probe-${i}')`)
  await warmUp(inA, probeRow(fam1), (m) => m.content.startsWith('probe-'))
  await warmUp(inC, probeRow(fam2), (m) => m.content.startsWith('probe-'))

  // B sends a message to family one (REST, RLS insert policy).
  const sent = await userB.client.from('messages')
    .insert({ family_id: fam1, content: 'hello family', sender_id: userB.user.id }).select().single()
  assert.ifError(sent.error)

  const got = await inA.waitFor((m) => m.id === sent.data.id)
  assert.equal(got.content, 'hello family')
  assert.equal(got.family_id, fam1)
  assert.equal(got.sender_id, userB.user.id)

  // C sends to family two. This proves C's subscription works.
  const sentC = await userC.client.from('messages')
    .insert({ family_id: fam2, content: 'other family', sender_id: userC.user.id }).select().single()
  assert.ifError(sentC.error)
  await inC.waitFor((m) => m.id === sentC.data.id)

  // Give the first event time to reach a wrong receiver, then check nobody got it.
  await sleep(1500)
  assert.ok(!inC.items.some((m) => m.id === sent.data.id), 'C must not see the message of family one')
  assert.ok(!inA.items.some((m) => m.id === sentC.data.id), 'A is filtered to family one')
  assert.equal(inAnon.items.length, 0, 'anon has no SELECT grant and gets nothing')
})

test('postgres_changes: UPDATE events carry the new row (markAsRead)', async () => {
  const inA = inbox()
  const ch = userA.client
    .channel(`messages-upd:${fam1}`)
    .on('postgres_changes', { event: 'UPDATE', schema: 'public', table: 'messages', filter: `family_id=eq.${fam1}` },
      (p) => inA.push(p.new))
  await subscribe(ch)
  const sent = await userB.client.from('messages')
    .insert({ family_id: fam1, content: 'read me', sender_id: userB.user.id }).select().single()
  assert.ifError(sent.error)
  // The UPDATE subscription may need a moment: update until the first event arrives.
  await warmUp(inA, (i) => psql(proj.ref, `update public.messages set read_by = '["probe-${i}"]'::jsonb where id = '${sent.data.id}'`),
    (m) => m.id === sent.data.id)
  psql(proj.ref, `update public.messages set read_by = '["${userA.user.id}"]'::jsonb where id = '${sent.data.id}'`)
  const got = await inA.waitFor((m) => m.id === sent.data.id && m.read_by[0] === userA.user.id)
  assert.deepEqual(got.read_by, [userA.user.id])
})

test('broadcast: subscribed senders and receivers, self option, REST send', async () => {
  const room = `room-${stamp}`
  const a = newClient()
  const b = newClient()
  const inB = inbox()
  const chB = b.channel(room, { config: { broadcast: { self: false } } })
    .on('broadcast', { event: 'ping' }, (m) => inB.push(m.payload))
  const inA = inbox()
  const chA = a.channel(room, { config: { broadcast: { self: true, ack: true } } })
    .on('broadcast', { event: 'ping' }, (m) => inA.push(m.payload))
  await Promise.all([subscribe(chB), subscribe(chA)])

  const ack = await chA.send({ type: 'broadcast', event: 'ping', payload: { n: 1 } })
  assert.equal(ack, 'ok')
  assert.deepEqual(await inB.waitFor((p) => p.n === 1), { n: 1 })
  assert.deepEqual(await inA.waitFor((p) => p.n === 1), { n: 1 }, 'self: true echoes to the sender')

  // The other direction: B does not get its own message (self: false).
  await chB.send({ type: 'broadcast', event: 'ping', payload: { n: 2 } })
  await inA.waitFor((p) => p.n === 2)
  await sleep(500)
  assert.ok(!inB.items.some((p) => p.n === 2), 'self: false does not echo')

  // A channel that never subscribed sends over HTTP (POST /realtime/v1/api/broadcast).
  const c = newClient()
  const rest = c.channel(room)
  const res = await rest.send({ type: 'broadcast', event: 'ping', payload: { n: 3 } })
  assert.equal(res, 'ok')
  await inB.waitFor((p) => p.n === 3)
  await c.removeChannel(rest)
})

test('broadcast: host mode reaches the tenant (POST /realtime/v1/api/broadcast)', async () => {
  const room = `hostroom-${stamp}`
  const inB = inbox()
  const chB = newClient().channel(room).on('broadcast', { event: 'hm' }, (m) => inB.push(m.payload))
  await subscribe(chB)
  const body = JSON.stringify({ messages: [{ topic: room, event: 'hm', payload: { via: 'host' } }] })
  const status = await new Promise((resolve, reject) => {
    const req = http.request({
      host: HOST, port: PORT, path: '/realtime/v1/api/broadcast', method: 'POST',
      headers: { host: `${proj.ref}.${BASE_DOMAIN}`, apikey: proj.anonKey, 'content-type': 'application/json', 'content-length': Buffer.byteLength(body) },
    }, (res) => { res.resume(); res.on('end', () => resolve(res.statusCode)) })
    req.on('error', reject)
    req.end(body)
  })
  assert.ok(status === 202 || status === 200, `broadcast status ${status}`)
  assert.deepEqual(await inB.waitFor((p) => p.via === 'host'), { via: 'host' })
})

test('presence: track, sync, join and leave', async () => {
  const room = `presence-${stamp}`
  const a = newClient()
  const b = newClient()
  const joinsA = inbox()
  const leavesA = inbox()
  const syncsA = inbox()
  const chA = a.channel(room, { config: { presence: { key: 'user-a' } } })
    .on('presence', { event: 'sync' }, () => syncsA.push(chA.presenceState()))
    .on('presence', { event: 'join' }, (p) => joinsA.push(p))
    .on('presence', { event: 'leave' }, (p) => leavesA.push(p))
  await subscribe(chA)
  assert.equal(await chA.track({ name: 'Ann', online: true }), 'ok')

  const chB = b.channel(room, { config: { presence: { key: 'user-b' } } })
  await subscribe(chB)
  assert.equal(await chB.track({ name: 'Bob', online: true }), 'ok')

  const joined = await joinsA.waitFor((p) => p.key === 'user-b')
  assert.equal(joined.newPresences[0].name, 'Bob')
  const state = await syncsA.waitFor((s) => Object.keys(s).length === 2)
  assert.deepEqual(Object.keys(state).sort(), ['user-a', 'user-b'])
  assert.equal(state['user-b'][0].name, 'Bob')

  await chB.untrack()
  const left = await leavesA.waitFor((p) => p.key === 'user-b')
  assert.equal(left.leftPresences[0].name, 'Bob')
})

test('replication slot: one slot per project, no WAL piles up', async () => {
  const st = await realtimeStatus()
  assert.equal(st.running, true)
  assert.ok(st.tenants >= 1)
  // Per project: the CDC slot (own name per tenant, the cluster is shared) and,
  // while a channel is open, Realtime's "messages" slot for database broadcasts.
  const mine = slotsOf(st, proj.ref).filter((s) => s.name.startsWith(`gb_rt_${proj.ref}`))
  assert.equal(mine.length, 1, `slots of this project: ${JSON.stringify(st.slots)}`)
  assert.equal(mine[0].temporary, true, 'slots die with their connection, so WAL cannot pile up after a crash')

  // Write a lot to a table that is not in the publication. The slot must keep up
  // and release the WAL, so retained WAL stays small.
  psql(proj.ref, `
    create table public.filler(id serial primary key, pad text);
    insert into public.filler(pad) select repeat('x', 1000) from generate_series(1, 5000);
    delete from public.filler;
  `)
  // The slot reads a bounded batch per poll, so right after the burst it still
  // holds some WAL. It must drain to (almost) nothing.
  const end = Date.now() + 90000
  let worst
  for (;;) {
    const after = slotsOf(await realtimeStatus(), proj.ref)
    assert.ok(after.length >= 1)
    worst = Math.max(...after.map((sl) => sl.retained_kb))
    for (const sl of after) assert.notEqual(sl.wal_status, 'lost')
    if (worst < 1024) break
    assert.ok(Date.now() < end, `slot still retains ${worst} KB of WAL after 90 s`)
    await sleep(2000)
  }
  assert.ok(worst < 1024)
})

let tenantsBefore

test('tenants: a second project shares the container but sees nothing of the first', async () => {
  tenantsBefore = (await realtimeStatus()).tenants
  p2 = await createProject(srv, `e2e-realtime-two-${stamp}`)
  const c2 = createClient(p2.url, p2.anonKey, opts)
  clients.push(c2)
  psql(p2.ref, `
    create table public.t(id int primary key, v text);
    alter publication supabase_realtime add table public.t;
    grant select on public.t to anon;
  `)
  // Same channel name and same table name as project one.
  const room = `iso-${stamp}`
  const in2 = inbox()
  const cdc2 = inbox()
  const ch2 = c2.channel(room)
    .on('broadcast', { event: 'ping' }, (m) => in2.push(m.payload))
    .on('postgres_changes', { event: 'INSERT', schema: 'public', table: 't' }, (p) => cdc2.push(p.new))
  const in1 = inbox()
  const ch1 = newClient().channel(room).on('broadcast', { event: 'ping' }, (m) => in1.push(m.payload))
  await Promise.all([subscribe(ch2), subscribe(ch1)])
  await warmUp(cdc2, (i) => psql(p2.ref, `insert into public.t values (${100 + i}, 'probe')`), (r) => r.v === 'probe')

  await ch1.send({ type: 'broadcast', event: 'ping', payload: { from: 'one' } })
  await in1.waitFor((p) => p.from === 'one', 5000).catch(() => {}) // self is off by default
  await ch2.send({ type: 'broadcast', event: 'ping', payload: { from: 'two' } })
  psql(p2.ref, `insert into public.t values (1, 'two')`)
  await cdc2.waitFor((r) => r.v === 'two')
  await sleep(1000)
  assert.ok(!in2.items.some((p) => p.from === 'one'), 'project two must not get project one broadcasts')
  assert.ok(!in1.items.some((p) => p.from === 'two'), 'project one must not get project two broadcasts')

  // The key of project one is worthless on project two.
  const r = await fetch(`${p2.url}/realtime/v1/websocket?apikey=${proj.anonKey}`)
  assert.equal(r.status, 401)
  // Both tenants hold their own slot.
  const st = await realtimeStatus()
  for (const ref of [proj.ref, p2.ref]) {
    assert.ok(slotsOf(st, ref).some((s) => s.name.startsWith(`gb_rt_${ref}`)), `cdc slot of ${ref}`)
  }
  console.log(`# realtime container memory with ${st.tenants} tenants and open channels: ${st.memory}`)
})

test('stop and start: tenant and slot go away and come back', async () => {
  assert.ok(p2, 'needs the second project')
  let r = await srv.admin.request('POST', `/projects/${p2.ref}/stop`)
  assert.equal(r.status, 204, r.text)
  const stopped = await fetch(`${p2.url}/realtime/v1/websocket?apikey=${p2.anonKey}`)
  assert.equal(stopped.status, 503, 'gateway refuses a stopped project')
  assert.equal(slotsOf(await realtimeStatus(), p2.ref).length, 0, 'a stopped project keeps no slot')

  r = await srv.admin.request('POST', `/projects/${p2.ref}/start`)
  assert.equal(r.status, 204, r.text)
  const c = createClient(p2.url, p2.anonKey, opts)
  clients.push(c)
  const got = inbox()
  const ch = c.channel(`again-${stamp}`)
    .on('postgres_changes', { event: 'INSERT', schema: 'public', table: 't' }, (p) => got.push(p.new))
  await subscribe(ch)
  await warmUp(got, (i) => psql(p2.ref, `insert into public.t values (${1000 + i}, 'probe')`), (row) => row.v === 'probe')
  psql(p2.ref, `insert into public.t values (2, 'after restart')`)
  await got.waitFor((row) => row.v === 'after restart')
})

test('delete: project delete removes tenant and slot', async () => {
  assert.ok(p2, 'needs the second project')
  assert.ok(slotsOf(await realtimeStatus(), p2.ref).length >= 1, 'slot exists while subscribed')
  // The channels are still open. An active slot would block DROP DATABASE,
  // so this fails unless the delete hook removes tenant and slot first.
  await deleteProject(srv, p2.ref)
  const st = await realtimeStatus()
  assert.equal(slotsOf(st, p2.ref).length, 0, 'slot is gone')
  // The gateway caches a project for 2 s. Online clients keep asking, so wait it out.
  let status
  for (let i = 0; i < 20; i++) {
    status = (await fetch(`${p2.url}/realtime/v1/websocket?apikey=${p2.anonKey}`)).status
    if (status === 404) break
    await sleep(500)
  }
  assert.equal(status, 404, 'project is gone')
  await sleep(1500)
  const after = await realtimeStatus()
  assert.equal(slotsOf(after, p2.ref).length, 0, 'no slot comes back')
  assert.equal(after.tenants, tenantsBefore, 'the deleted project left no tenant behind')
  // Project one is untouched.
  assert.ok(slotsOf(st, proj.ref).some((s) => s.name.startsWith(`gb_rt_${proj.ref}`)))
  p2 = null
})
