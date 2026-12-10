import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { type KilerstackClient, createClient } from '../../src/index.js'
import type { RealtimeChannel, SubscribeStatus } from '../../src/index.js'
import { type Project, createProject, deleteProject, haveServer, quiet, sleep, sql, uniq, until } from './env.js'

const skip = haveServer() ? false : 'set KS_ADMIN_PASSWORD (and run a server) to run the integration tests'
let p: Project
const clients: KilerstackClient[] = []
const pw = 'Passw0rd!ts-client'

const mk = (key = p?.anonKey, extra: Record<string, unknown> = {}) => {
  const c = createClient(p.url, key, { ...quiet, ...extra })
  clients.push(c)
  return c
}

function join(ch: RealtimeChannel, timeoutMs = 15000): Promise<SubscribeStatus> {
  return new Promise((resolve, reject) => {
    const t = setTimeout(() => reject(new Error(`subscribe timeout: ${ch.topic}`)), timeoutMs)
    ch.subscribe((s) => {
      if (s === 'SUBSCRIBED' || s === 'CHANNEL_ERROR' || s === 'TIMED_OUT') {
        clearTimeout(t)
        resolve(s)
      }
    })
  })
}

before(async () => {
  if (skip) return
  p = await createProject(uniq('ts-rt'))
  await sql(p, `
    create table public.items (id int primary key, v text);
    alter publication supabase_realtime add table public.items;
    grant select on public.items to anon, authenticated; grant all on public.items to service_role;
    create policy items_read on public.items for select using (true);
    create policy priv_read on realtime.messages for select to authenticated using (realtime.topic() like 'priv-%' and extension in ('broadcast', 'presence'));
    create policy priv_write on realtime.messages for insert to authenticated with check (realtime.topic() like 'priv-%' and extension in ('broadcast', 'presence'));
  `)
})
after(async () => {
  for (const c of clients) await c.close().catch(() => {})
  await deleteProject(p)
})

test('broadcast between two clients, with self and ack', { skip }, async () => {
  const a = mk()
  const b = mk()
  const room = uniq('bc')
  const inB: unknown[] = []
  const inA: unknown[] = []
  const chB = b.channel(room).on('broadcast', { event: 'ping' }, (m) => inB.push(m.payload))
  const chA = a.channel(room, { broadcast: { self: true, ack: true } }).on('broadcast', { event: 'ping' }, (m) => inA.push(m.payload))
  assert.equal(await join(chB), 'SUBSCRIBED')
  assert.equal(await join(chA), 'SUBSCRIBED')
  assert.equal(await chA.send({ type: 'broadcast', event: 'ping', payload: { n: 1, text: 'héllo ✓' } }), 'ok')
  await until(() => inB.length >= 1 && inA.length >= 1, 'both clients receive')
  assert.deepEqual(inB[0], { n: 1, text: 'héllo ✓' })
  assert.deepEqual(inA[0], { n: 1, text: 'héllo ✓' }, 'self: true gives the sender its own message')
  await chB.send({ type: 'broadcast', event: 'ping', payload: { n: 2 } })
  await until(() => inA.length >= 2, 'A receives from B')
  assert.deepEqual(inA[1], { n: 2 })
  assert.equal(inB.length, 1, 'self: false does not echo to B')
})

test('send over HTTP from a client that did not subscribe', { skip }, async () => {
  const room = uniq('http')
  const got: unknown[] = []
  const sub = mk()
  await join(sub.channel(room).on('broadcast', { event: 'note' }, (m) => got.push(m.payload)))
  const sender = mk()
  assert.equal(await sender.channel(room).send({ type: 'broadcast', event: 'note', payload: { via: 'http' } }), 'ok')
  await until(() => got.length === 1, 'the HTTP broadcast arrives')
  assert.deepEqual(got[0], { via: 'http' })
})

test('presence: track, sync, join, leave across two clients', { skip }, async () => {
  const room = uniq('pr')
  const a = mk()
  const b = mk()
  const joinsA: { key: string; names: string[] }[] = []
  const leavesA: string[] = []
  let syncsA = 0
  const chA = a.channel(room, { presence: { key: 'user-a' } })
    .on('presence', { event: 'sync' }, () => syncsA++)
    .on('presence', { event: 'join' }, (x) => joinsA.push({ key: x.key, names: x.newPresences.map((m) => String(m.name)) }))
    .on('presence', { event: 'leave' }, (x) => leavesA.push(x.key))
  await join(chA)
  assert.equal(await chA.track({ name: 'Ada' }), 'ok')
  const chB = b.channel(room, { presence: { key: 'user-b' } }).on('presence', { event: 'sync' }, () => {})
  await join(chB)
  assert.equal(await chB.track({ name: 'Bo' }), 'ok')
  await until(() => Object.keys(chA.presenceState()).sort().join() === 'user-a,user-b', 'A sees both users')
  await until(() => Object.keys(chB.presenceState()).sort().join() === 'user-a,user-b', 'B sees both users')
  assert.equal(chA.presenceState()['user-b']![0]!.name, 'Bo')
  assert.ok(chA.presenceState()['user-b']![0]!.presence_ref)
  assert.ok(joinsA.some((j) => j.key === 'user-b' && j.names[0] === 'Bo'))
  assert.ok(syncsA >= 2)
  assert.equal(await chB.untrack(), 'ok')
  await until(() => leavesA.includes('user-b'), 'A sees B leave')
  assert.deepEqual(Object.keys(chA.presenceState()), ['user-a'])
  // A channel that leaves also leaves the presence list.
  await chA.track({ name: 'Ada again' })
  assert.equal(chA.presenceState()['user-a']!.at(-1)!.name, 'Ada again')
})

test('postgres_changes: INSERT, UPDATE, DELETE and a filter', { skip }, async () => {
  const c = mk()
  const all: { type: string; id: unknown; v?: unknown; old?: unknown }[] = []
  const filtered: string[] = []
  const ch = c.channel(uniq('pg'))
    .on('postgres_changes', { event: '*', schema: 'public', table: 'items' }, (e) => all.push({ type: e.eventType, id: (e.new as any).id ?? (e.old as any).id, v: (e.new as any).v, old: e.old }))
    .on('postgres_changes', { event: 'INSERT', schema: 'public', table: 'items', filter: 'id=eq.7' }, (e) => filtered.push(e.eventType))
  assert.equal(await join(ch), 'SUBSCRIBED')
  await sleep(500)
  const svc = p.service
  assert.equal((await svc.from('items').insert({ id: 7, v: 'seven' })).error, null)
  assert.equal((await svc.from('items').insert({ id: 8, v: 'eight' })).error, null)
  assert.equal((await svc.from('items').update({ v: 'seven!' }).eq('id', 7)).error, null)
  assert.equal((await svc.from('items').delete().eq('id', 7)).error, null)
  await until(() => all.length >= 4, 'four change events', 20000)
  assert.deepEqual(all.map((e) => e.type), ['INSERT', 'INSERT', 'UPDATE', 'DELETE'])
  assert.equal(all[2]!.v, 'seven!')
  assert.deepEqual(all[3]!.old, { id: 7 }, 'the old record of a DELETE has the key')
  assert.deepEqual(filtered, ['INSERT'], 'the id=eq.7 filter sees only that INSERT')
})

test('postgres_changes for a table that is not published reports CHANNEL_ERROR', { skip }, async () => {
  const c = mk()
  const ch = c.channel(uniq('pgbad')).on('postgres_changes', { event: '*', schema: 'public', table: 'no_such_table' }, () => {})
  const seen: string[] = []
  ch.subscribe((s, e) => seen.push(`${s}${e ? ':' + e.message : ''}`))
  await until(() => seen.some((x) => x.startsWith('CHANNEL_ERROR')), 'an error status', 20000)
  assert.match(seen.find((x) => x.startsWith('CHANNEL_ERROR'))!, /Unable to subscribe to changes/)
})

test('private channel: the join needs a policy; a signed-in user passes', { skip }, async () => {
  const denied = mk()
  assert.equal(await join(denied.channel('priv-denied', { private: true })), 'CHANNEL_ERROR', 'anon has no policy')
  const user = mk()
  await user.auth.signUp({ email: `${uniq('rt')}@example.com`, password: pw })
  const got: unknown[] = []
  const ch = user.channel('priv-ok', { private: true, broadcast: { self: true } }).on('broadcast', { event: 'x' }, (m) => got.push(m.payload))
  assert.equal(await join(ch), 'SUBSCRIBED')
  await ch.send({ type: 'broadcast', event: 'x', payload: { ok: 1 } })
  await until(() => got.length === 1, 'the private message')
  // The same room name outside the policy pattern is refused for a user too.
  assert.equal(await join(user.channel('other-private', { private: true })), 'CHANNEL_ERROR')
})

test('the session token reaches realtime: a private channel works after sign-in on an existing client', { skip }, async () => {
  const c = mk()
  assert.equal(await join(c.channel('priv-late-a', { private: true })), 'CHANNEL_ERROR')
  await c.auth.signUp({ email: `${uniq('late')}@example.com`, password: pw })
  await sleep(100)
  assert.equal(await join(c.channel('priv-late-b', { private: true })), 'SUBSCRIBED')
})

test('a dropped connection reconnects and the channel joins again', { skip }, async () => {
  const c = mk(p.anonKey, { realtime: { reconnectDelaysMs: [100] } })
  const other = mk()
  const room = uniq('drop')
  const got: unknown[] = []
  const statuses: string[] = []
  const ch = c.channel(room).on('broadcast', { event: 'again' }, (m) => got.push(m.payload))
  ch.subscribe((s) => statuses.push(s))
  await until(() => statuses.includes('SUBSCRIBED'), 'first join')
  ;(c.realtime as unknown as { ws: { close: () => void } }).ws.close()
  await until(() => statuses.filter((s) => s === 'SUBSCRIBED').length === 2, 'rejoin after the drop', 20000)
  assert.ok(statuses.includes('CHANNEL_ERROR'))
  const o = other.channel(room)
  await join(o)
  await o.send({ type: 'broadcast', event: 'again', payload: { n: 1 } })
  await until(() => got.length === 1, 'a message after the rejoin')
})

test('the heartbeat keeps an idle connection open', { skip }, async () => {
  const c = mk(p.anonKey, { realtime: { heartbeatIntervalMs: 300 } })
  const statuses: string[] = []
  const ch = c.channel(uniq('idle'))
  ch.subscribe((s) => statuses.push(s))
  await until(() => statuses.includes('SUBSCRIBED'), 'join')
  await sleep(1500)
  assert.deepEqual(statuses, ['SUBSCRIBED'])
  assert.equal(c.realtime.isConnected(), true)
})

test('removeChannel leaves; a message to that room no longer arrives', { skip }, async () => {
  const c = mk()
  const room = uniq('rm')
  const got: unknown[] = []
  const ch = c.channel(room).on('broadcast', { event: 'e' }, (m) => got.push(m.payload))
  await join(ch)
  assert.equal(await c.removeChannel(ch), 'ok')
  const other = mk()
  const o = other.channel(room)
  await join(o)
  await o.send({ type: 'broadcast', event: 'e', payload: 1 })
  await sleep(500)
  assert.deepEqual(got, [])
})
