// Realtime protocol and behaviour checks that must hold in both modes
// (KILERSTACK_REALTIME=container and builtin): raw Phoenix frames, private
// channels with RLS on realtime.messages, database broadcasts, replay,
// token errors. A few tests only make sense for the built-in server; they
// skip themselves in container mode.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { createHmac, randomUUID } from 'node:crypto'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject, psql, psqlReload } from './helpers/server.mjs'

const opts = { auth: { persistSession: false, autoRefreshToken: false } }
const stamp = Date.now()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

// The mode comes from the environment (the server started by startServer inherits it).
const BUILTIN = process.env.KILERSTACK_REALTIME === 'builtin'
let srv, proj, mode
const clients = []
const sockets = new Set()

const b64 = (o) => Buffer.from(JSON.stringify(o)).toString('base64url')
function sign(claims, secret = proj.jwtSecret) {
  const h = b64({ alg: 'HS256', typ: 'JWT' }); const p = b64(claims)
  return `${h}.${p}.${createHmac('sha256', secret).update(`${h}.${p}`).digest('base64url')}`
}
const inFuture = () => Math.floor(Date.now() / 1000) + 3600

/** A raw Phoenix client: frames in, frames out, no realtime-js. */
function rawSocket(vsn, { apikey = () => proj.anonKey } = {}) {
  const base = proj.url.replace(/^http/, 'ws') + '/realtime/v1/websocket'
  const ws = new WebSocket(`${base}?apikey=${apikey()}&vsn=${vsn}`)
  ws.binaryType = 'arraybuffer'
  sockets.add(ws)
  const frames = []
  const waiters = []
  let ref = 0
  const decode = (data) => {
    if (typeof data === 'string') {
      if (vsn === '1.0.0') { const o = JSON.parse(data); return { joinRef: o.join_ref ?? null, ref: o.ref, topic: o.topic, event: o.event, payload: o.payload } }
      const [joinRef, r, topic, event, payload] = JSON.parse(data)
      return { joinRef, ref: r, topic, event, payload }
    }
    const v = new DataView(data)
    assert.equal(v.getUint8(0), 4, 'binary frame kind 4 (user broadcast)')
    const tl = v.getUint8(1); const el = v.getUint8(2); const ml = v.getUint8(3); const enc = v.getUint8(4)
    const dec = new TextDecoder(); let off = 5
    const topic = dec.decode(data.slice(off, off + tl)); off += tl
    const event = dec.decode(data.slice(off, off + el)); off += el
    const meta = ml ? JSON.parse(dec.decode(data.slice(off, off + ml))) : null; off += ml
    const body = data.slice(off)
    return { binary: true, topic, event: 'broadcast', userEvent: event, meta, payload: enc === 1 ? JSON.parse(dec.decode(body)) : Array.from(new Uint8Array(body)) }
  }
  ws.onmessage = (e) => { frames.push(decode(e.data)); waiters.splice(0).forEach((w) => w()) }
  const open = new Promise((resolve, reject) => { ws.onopen = resolve; ws.onerror = () => reject(new Error('websocket error')) })
  const api = {
    ws, frames, open,
    send(topic, event, payload, joinRef = '1') {
      const r = String(++ref)
      ws.send(vsn === '1.0.0' ? JSON.stringify({ topic, event, payload, ref: r, join_ref: joinRef }) : JSON.stringify([joinRef, r, topic, event, payload]))
      return r
    },
    async next(pred = () => true, ms = 15000) {
      const end = Date.now() + ms
      for (;;) {
        const i = frames.findIndex(pred)
        if (i >= 0) return frames.splice(i, 1)[0]
        const left = end - Date.now()
        if (left <= 0) throw new Error(`no frame within ${ms} ms; queued: ${JSON.stringify(frames).slice(0, 800)}`)
        await new Promise((r) => { waiters.push(r); setTimeout(r, left) })
      }
    },
    async none(ms = 400) { await sleep(ms); assert.equal(frames.length, 0, `unexpected frames ${JSON.stringify(frames).slice(0, 500)}`) },
    close() { ws.close() },
  }
  return api
}

const joinCfg = (extra = {}) => ({ config: { broadcast: { ack: false, self: false }, presence: { key: '', enabled: false }, postgres_changes: [], private: false, ...extra }, access_token: proj.anonKey })

before(async () => {
  srv = await startServer()
  mode = (await srv.admin.request('GET', '/realtime')).json.mode ?? 'container'
  assert.equal(mode === 'builtin', BUILTIN, `the server runs in ${mode} mode, KILERSTACK_REALTIME=${process.env.KILERSTACK_REALTIME ?? ''}`)
  proj = await createProject(srv, `e2e-rt-proto-${stamp}`)
  await psqlReload(proj.ref, `
    create table public.items (id int primary key, v text);
    alter publication supabase_realtime add table public.items;
    create policy proto_read on realtime.messages for select to authenticated
      using (realtime.topic() like 'priv-%' and extension in ('broadcast', 'presence'));
    create policy proto_write on realtime.messages for insert to authenticated
      with check (realtime.topic() like 'priv-w%' and extension in ('broadcast', 'presence'));
  `)
})

after(async () => {
  for (const ws of sockets) { try { ws.close() } catch { /* ignore */ } }
  for (const c of clients) { try { await c.removeAllChannels() } catch { /* ignore */ } }
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

for (const vsn of ['1.0.0', '2.0.0']) {
  test(`protocol ${vsn}: heartbeat, join reply, leave, unmatched topic`, async () => {
    const s = rawSocket(vsn)
    await s.open
    const hb = s.send('phoenix', 'heartbeat', {}, null)
    const hr = await s.next((f) => f.topic === 'phoenix')
    assert.equal(hr.event, 'phx_reply'); assert.equal(hr.ref, hb); assert.deepEqual(hr.payload, { status: 'ok', response: {} })

    const jr = s.send('realtime:proto', 'phx_join', joinCfg())
    const reply = await s.next((f) => f.event === 'phx_reply' && f.topic === 'realtime:proto')
    assert.equal(reply.ref, jr)
    assert.equal(reply.payload.status, 'ok')
    assert.deepEqual(reply.payload.response, { postgres_changes: [] })
    if (vsn === '2.0.0') assert.equal(reply.joinRef, '1')

    // A push to a topic that was not joined.
    const ur = s.send('realtime:other', 'broadcast', { type: 'broadcast', event: 'x', payload: {} })
    const un = await s.next((f) => f.ref === ur)
    assert.deepEqual(un.payload, { status: 'error', response: { reason: 'unmatched topic' } })

    const lr = s.send('realtime:proto', 'phx_leave', {})
    const lreply = await s.next((f) => f.ref === lr)
    assert.equal(lreply.payload.status, 'ok')
    const close = await s.next((f) => f.event === 'phx_close')
    assert.equal(close.topic, 'realtime:proto'); assert.deepEqual(close.payload, {})
    s.close()
  })

  test(`protocol ${vsn}: broadcast with self and ack, frame shape`, async () => {
    const s = rawSocket(vsn)
    await s.open
    s.send('realtime:proto-b', 'phx_join', joinCfg({ broadcast: { ack: true, self: true } }))
    await s.next((f) => f.event === 'phx_reply')
    const r = s.send('realtime:proto-b', 'broadcast', { type: 'broadcast', event: 'ping', payload: { a: [1, { b: 'ü' }] } })
    const msg = await s.next((f) => f.event === 'broadcast')
    const ack = await s.next((f) => f.ref === r)
    assert.deepEqual(ack.payload, { status: 'ok', response: {} })
    if (msg.binary) assert.deepEqual([msg.userEvent, msg.payload], ['ping', { a: [1, { b: 'ü' }] }])
    else assert.deepEqual(msg.payload, { event: 'ping', payload: { a: [1, { b: 'ü' }] }, type: 'broadcast' })
    s.close()
  })

  test(`protocol ${vsn}: join with a bad token fails with the Elixir message`, async () => {
    const s = rawSocket(vsn)
    await s.open
    const now = Math.floor(Date.now() / 1000)
    const cases = [
      ['garbage', 'MalformedJWT: The token provided is not a valid JWT'],
      [sign({ role: 'anon', exp: now - 100 }), /^InvalidJWTToken: Token has expired \d+ seconds ago$/],
      [sign({ role: 'anon' }), 'InvalidJWTToken: Fields `role` and `exp` are required in JWT'],
      [sign({ role: 'anon', exp: now + 100 }, 'wrong-secret'), 'JwtSignatureError: Failed to validate JWT signature'],
    ]
    for (const [token, want] of cases) {
      const jr = s.send('realtime:badtok', 'phx_join', { ...joinCfg(), access_token: token }, String(Math.random()))
      const f = await s.next((x) => x.ref === jr, 20000)
      assert.equal(f.payload.status, 'error')
      if (want instanceof RegExp) assert.match(f.payload.response.reason, want); else assert.equal(f.payload.response.reason, want)
    }
    s.close()
  })
}

test('protocol 2.0.0: a bad access_token closes the channel (system error, then phx_close)', async () => {
  const s = rawSocket('2.0.0')
  await s.open
  s.send('realtime:tok', 'phx_join', joinCfg())
  await s.next((f) => f.event === 'phx_reply')
  s.send('realtime:tok', 'access_token', { access_token: sign({ role: 'anon', exp: inFuture() }) })
  await s.none(300) // a good token gets no reply
  s.send('realtime:tok', 'access_token', { access_token: 'garbage' })
  const sys = await s.next((f) => f.event === 'system')
  assert.deepEqual(sys.payload, { message: 'The token provided is not a valid JWT', status: 'error', extension: 'system', channel: 'tok' })
  const close = await s.next((f) => f.event === 'phx_close')
  assert.equal(close.topic, 'realtime:tok')
  s.close()
})

test('postgres_changes: payload shape, ids and the system message (raw frames)', async () => {
  const s = rawSocket('1.0.0')
  await s.open
  const jr = s.send('realtime:cdc-raw', 'phx_join', joinCfg({ postgres_changes: [{ event: '*', schema: 'public', table: 'items' }, { event: 'INSERT', schema: 'public', table: 'items', filter: 'id=eq.7' }] }))
  const reply = await s.next((f) => f.ref === jr)
  const pgs = reply.payload.response.postgres_changes
  assert.equal(pgs.length, 2)
  assert.deepEqual(pgs.map(({ id, ...x }) => x), [{ event: '*', schema: 'public', table: 'items' }, { event: 'INSERT', schema: 'public', table: 'items', filter: 'id=eq.7' }])
  assert.ok(pgs.every((p) => Number.isInteger(p.id)) && pgs[0].id !== pgs[1].id)
  const sys = await s.next((f) => f.event === 'system')
  assert.deepEqual(sys.payload, { message: 'Subscribed to PostgreSQL', status: 'ok', extension: 'postgres_changes', channel: 'cdc-raw' })

  // A cold tenant of the Elixir server can miss the first rows: write until one arrives.
  let n = 100
  const evs = []
  const end = Date.now() + 30000
  while (!evs.length && Date.now() < end) {
    psql(proj.ref, `insert into public.items values (${n++}, 'probe')`)
    try { evs.push(await s.next((f) => f.event === 'postgres_changes', 1200)) } catch { /* retry */ }
  }
  assert.ok(evs.length, 'no postgres_changes event')
  psql(proj.ref, `insert into public.items values (7, 'seven'); update public.items set v = 'seven!' where id = 7; delete from public.items where id = 7;`)
  // Three frames: the INSERT matches both bindings (one frame with both ids), UPDATE and DELETE match the first.
  const isMine = (f) => f.event === 'postgres_changes' && !String(f.payload.data.record?.v ?? '').startsWith('probe')
  const got = []
  while (got.length < 3) got.push(await s.next(isMine, 8000))
  const ins = got.find((f) => f.payload.data.type === 'INSERT')
  assert.deepEqual([...ins.payload.ids].sort(), [pgs[0].id, pgs[1].id].sort(), 'the id filter binding gets the INSERT of id 7')
  assert.equal(got.filter((f) => f.payload.ids.includes(pgs[1].id)).length, 1, 'and nothing else')
  assert.deepEqual(Object.keys(ins.payload.data).sort(), ['columns', 'commit_timestamp', 'errors', 'record', 'schema', 'table', 'type'])
  assert.deepEqual(ins.payload.data.columns, [{ name: 'id', type: 'int4' }, { name: 'v', type: 'text' }])
  assert.equal(ins.payload.data.errors, null)
  const upd = got.find((f) => f.payload.data.type === 'UPDATE')
  assert.deepEqual(upd.payload.data.old_record, { id: 7 }, 'default replica identity: the old record has the key only')
  assert.deepEqual(upd.payload.ids, [pgs[0].id])
  const del = got.find((f) => f.payload.data.type === 'DELETE')
  assert.equal(del.payload.data.record, undefined); assert.deepEqual(del.payload.data.old_record, { id: 7 })
  s.close()
})

test('postgres_changes: a binding on an unpublished table sends a system error; with wait the join fails', async () => {
  const s = rawSocket('1.0.0')
  await s.open
  const jr = s.send('realtime:cdc-miss', 'phx_join', joinCfg({ postgres_changes: [{ event: '*', schema: 'public', table: 'no_such_table' }] }))
  const reply = await s.next((f) => f.ref === jr)
  assert.equal(reply.payload.status, 'ok')
  const sys = await s.next((f) => f.event === 'system')
  assert.equal(sys.payload.status, 'error'); assert.equal(sys.payload.extension, 'postgres_changes')
  assert.match(sys.payload.message, /^Unable to subscribe to changes with given parameters\. Please check Realtime is enabled for the given connect parameters: \[event: \*, schema: public, table: no_such_table, filters: \[\]/)

  const wr = s.send('realtime:cdc-wait', 'phx_join', joinCfg({ postgres_changes: [{ event: '*', schema: 'public', table: 'no_such_table' }], postgres_changes_options: { wait: true, timeout: 3000 } }), '2')
  const w = await s.next((f) => f.ref === wr, 30000)
  assert.equal(w.payload.status, 'error')
  assert.match(w.payload.response.reason, /^RealtimeDisabledForConfiguration: Unable to subscribe to changes/)
  s.close()
})

/** A signed-in client whose realtime socket carries the user's token. */
async function userClient(label) {
  const c = createClient(proj.url, proj.anonKey, opts)
  clients.push(c)
  const { data, error } = await c.auth.signUp({ email: `${label}-${stamp}@example.com`, password: 'Passw0rd!e2e-proto' })
  assert.ifError(error)
  await c.realtime.setAuth(data.session.access_token)
  return { client: c, id: data.user.id, token: data.session.access_token }
}

function subscribeOnce(ch, ms = 30000) {
  return new Promise((resolve, reject) => {
    const t = setTimeout(() => reject(new Error(`subscribe timeout: ${ch.topic}`)), ms)
    ch.subscribe((st, err) => {
      if (st === 'SUBSCRIBED') { clearTimeout(t); resolve(ch) }
      if (st === 'CHANNEL_ERROR') { clearTimeout(t); reject(err ?? new Error('CHANNEL_ERROR')) }
    })
  })
}

test('private channels: join needs a policy, broadcast needs a write policy, presence follows the policies', async () => {
  const A = await userClient('priv-a')
  const B = await userClient('priv-b')
  const got = []
  const chB = B.client.channel('priv-w1', { config: { private: true } }).on('broadcast', { event: 'hello' }, (m) => got.push(m.payload))
  await subscribeOnce(chB)
  const chA = A.client.channel('priv-w1', { config: { private: true, broadcast: { ack: true } } })
  await subscribeOnce(chA)
  assert.equal(await chA.send({ type: 'broadcast', event: 'hello', payload: { n: 1 } }), 'ok')
  await sleep(800)
  assert.deepEqual(got, [{ n: 1 }])

  // priv-ro: read policy only. The send is refused (no write policy).
  const ro = A.client.channel('priv-ro', { config: { private: true, broadcast: { ack: true } } })
  await subscribeOnce(ro)
  const sent = await ro.send({ type: 'broadcast', event: 'hello', payload: { n: 2 } })
  assert.notEqual(sent, 'ok', `a send without a write policy must not be acknowledged, got ${sent}`)

  // No policy for this topic: the join is refused.
  const nope = A.client.channel('secret-room', { config: { private: true } })
  await assert.rejects(subscribeOnce(nope, 25000), /Unauthorized: You do not have permissions to read from this Channel topic: secret-room/)
  await A.client.removeChannel(nope)
  // An anonymous client has no policy at all.
  const anon = createClient(proj.url, proj.anonKey, opts); clients.push(anon)
  await assert.rejects(subscribeOnce(anon.channel('priv-w1', { config: { private: true } }), 25000), /Unauthorized/)
  for (const c of [chA, chB, ro]) await c.unsubscribe()
})

test('database broadcasts: realtime.send, realtime.broadcast_changes and direct inserts reach private and public channels', async () => {
  const A = await userClient('db-a')
  const priv = []; const pub = []; const changes = []
  const chPriv = A.client.channel('priv-db1', { config: { private: true } }).on('broadcast', { event: '*' }, (m) => priv.push([m.event, m.payload]))
  await subscribeOnce(chPriv)
  const anon = createClient(proj.url, proj.anonKey, opts); clients.push(anon)
  const chPub = anon.channel('priv-db1').on('broadcast', { event: '*' }, (m) => pub.push([m.event, m.payload]))
  await subscribeOnce(chPub)
  const chChanges = A.client.channel('priv-dbchanges', { config: { private: true } }).on('broadcast', { event: '*' }, (m) => changes.push([m.event, m.payload]))
  await subscribeOnce(chChanges)

  psql(proj.ref, `
    create table if not exists public.bc (id int primary key, v text);
    create or replace function public.bc_trg() returns trigger language plpgsql security definer as $$
      begin perform realtime.broadcast_changes('priv-dbchanges', tg_op, tg_op, tg_table_name, tg_table_schema, new, old); return null; end $$;
    drop trigger if exists bc_t on public.bc;
    create trigger bc_t after insert or update or delete on public.bc for each row execute function public.bc_trg();
    select realtime.send('{"a": 1}'::jsonb, 'dbsend', 'priv-db1', true);
    select realtime.send('{"b": 2}'::jsonb, 'dbpub', 'priv-db1', false);
    insert into realtime.messages (topic, extension, event, payload, private) values ('priv-db1', 'broadcast', 'direct', '{"c": 3}', true);
    insert into public.bc values (1, 'x'); update public.bc set v = 'y' where id = 1; delete from public.bc where id = 1;`)
  const wait = async (arr, n) => { const end = Date.now() + 15000; while (arr.length < n && Date.now() < end) await sleep(100) }
  await wait(priv, 2); await wait(pub, 1); await wait(changes, 3)
  await sleep(500)
  assert.deepEqual(priv.map((x) => x[0]).sort(), ['dbsend', 'direct'])
  assert.deepEqual(priv.find((x) => x[0] === 'dbsend')[1].a, 1)
  assert.deepEqual(pub.map((x) => x[0]), ['dbpub'], 'a public channel gets only the public message')
  assert.deepEqual(changes.map((x) => x[0]), ['INSERT', 'UPDATE', 'DELETE'])
  const upd = changes[1][1]
  assert.equal(upd.operation, 'UPDATE'); assert.equal(upd.table, 'bc'); assert.equal(upd.schema, 'public')
  assert.deepEqual([upd.record.v, upd.old_record.v], ['y', 'x'])
  for (const c of [chPriv, chPub, chChanges]) await c.unsubscribe()
})

test('http broadcast: the batch endpoint accepts, drops private messages without a write policy, rejects bad tokens', async () => {
  const A = await userClient('http-a')
  const got = []
  const ch = A.client.channel('priv-w2', { config: { private: true } }).on('broadcast', { event: '*' }, (m) => got.push([m.event, m.payload]))
  const ro = []
  const chRo = A.client.channel('priv-ro2', { config: { private: true } }).on('broadcast', { event: '*' }, (m) => ro.push(m.event))
  await subscribeOnce(ch); await subscribeOnce(chRo)
  const post = (path, token, body) => fetch(`${proj.url}/realtime/v1/api/broadcast${path}`, { method: 'POST', headers: { apikey: proj.anonKey, authorization: `Bearer ${token}`, 'content-type': 'application/json' }, body: JSON.stringify(body) })
  const ok = await post('', A.token, { messages: [{ topic: 'priv-w2', event: 'viaHttp', payload: { x: 1 }, private: true }, { topic: 'priv-ro2', event: 'denied', payload: {}, private: true }] })
  assert.equal(ok.status, 202)
  const end = Date.now() + 10000
  while (!got.length && Date.now() < end) await sleep(100)
  await sleep(500)
  assert.deepEqual(got, [['viaHttp', { x: 1 }]])
  assert.deepEqual(ro, [], 'a private message without a write policy is dropped')
  const bad = await post('', 'garbage', { messages: [{ topic: 'x', event: 'e', payload: {} }] })
  assert.equal(bad.status, 401)
  await ch.unsubscribe(); await chRo.unsubscribe()
})

test('builtin: the one-message http endpoint (httpSend) delivers and refuses without a write policy', { skip: !BUILTIN && 'builtin only: the container gateway has no such route' }, async () => {
  const A = await userClient('http-b')
  const got = []
  const ch = A.client.channel('priv-w4', { config: { private: true } }).on('broadcast', { event: 'one' }, (m) => got.push(m.payload))
  await subscribeOnce(ch)
  const res = await ch.httpSend('one', { y: 2 })
  assert.deepEqual(res, { success: true })
  const end = Date.now() + 10000
  while (!got.length && Date.now() < end) await sleep(100)
  assert.deepEqual(got, [{ y: 2 }])
  const ro = A.client.channel('priv-ro3', { config: { private: true } })
  await subscribeOnce(ro)
  await assert.rejects(ro.httpSend('no', {}), /Unauthorized|Forbidden|403/)
  await ch.unsubscribe(); await ro.unsubscribe()
})

test('builtin: the first row after SUBSCRIBED is delivered on a cold tenant, no probe rows', { skip: !BUILTIN && 'builtin only: the Elixir server misses rows on a cold tenant' }, async () => {
  const p = await createProject(srv, `e2e-rt-cold-${stamp}`)
  try {
    psql(p.ref, `create table public.cold (id int primary key, v text); alter publication supabase_realtime add table public.cold; grant select on public.cold to anon;`)
    for (let round = 0; round < 3; round++) {
      const c = createClient(p.url, p.anonKey, opts); clients.push(c)
      const got = []
      const ch = c.channel(`cold-${round}`).on('postgres_changes', { event: 'INSERT', schema: 'public', table: 'cold' }, (x) => got.push(x.new.id))
      await subscribeOnce(ch)
      psql(p.ref, `insert into public.cold values (${round}, 'first')`) // right after SUBSCRIBED
      const end = Date.now() + 5000
      while (!got.length && Date.now() < end) await sleep(20)
      assert.deepEqual(got, [round], `round ${round}: the row written right after SUBSCRIBED must arrive`)
      await c.removeChannel(ch)
    }
  } finally {
    await deleteProject(srv, p.ref)
  }
})

test('builtin: realtime.messages has its day partitions before the first private join; admin status shows the mode', { skip: !BUILTIN && 'builtin only' }, async () => {
  const parts = psql(proj.ref, `select count(*) from pg_inherits where inhparent = 'realtime.messages'::regclass`).trim()
  assert.ok(Number(parts) >= 4, `partitions: ${parts}`)
  const st = (await srv.admin.request('GET', '/realtime')).json
  assert.equal(st.mode, 'builtin'); assert.equal(st.running, true); assert.ok(st.tenants >= 1); assert.match(st.memory, /MiB/)
  assert.equal(st.container, '')
})

test('builtin: replay and persisted broadcasts on a private channel', { skip: !BUILTIN && 'builtin only' }, async () => {
  const A = await userClient('replay-a')
  const post = (path, body) => fetch(`${proj.url}/realtime/v1/api/broadcast${path}`, { method: 'POST', headers: { apikey: proj.anonKey, authorization: `Bearer ${A.token}`, 'content-type': 'application/json' }, body: JSON.stringify(body) })
  const since = Date.now() - 1000
  assert.equal((await post('/priv-w3/events/old?private=true&persist=true', { n: 1 })).status, 202)
  assert.equal((await post('/priv-w3/events/old?private=true&persist=true', { n: 2 })).status, 202)
  await sleep(500)
  const got = []
  const ch = A.client.channel('priv-w3', { config: { private: true, broadcast: { replay: { since, limit: 10 } } } }).on('broadcast', { event: 'old' }, (m) => got.push([m.payload, m.meta?.replayed === true]))
  await subscribeOnce(ch)
  const end = Date.now() + 5000
  while (got.length < 2 && Date.now() < end) await sleep(50)
  assert.deepEqual(got, [[{ n: 1, id: got[0][0].id }, true], [{ n: 2, id: got[1][0].id }, true]])
  await ch.unsubscribe()
})

test('builtin: settings from the panel apply at once (private only, channels per client)', { skip: !BUILTIN && 'builtin only' }, async () => {
  const put = (b) => srv.admin.request('PUT', `/projects/${proj.ref}/realtime/settings`, b)
  assert.equal((await put({ private_only: true })).status, 204)
  const s = rawSocket('1.0.0'); await s.open
  const jr = s.send('realtime:po', 'phx_join', joinCfg())
  const f = await s.next((x) => x.ref === jr, 20000)
  assert.equal(f.payload.status, 'error'); assert.match(f.payload.response.reason, /^PrivateOnly/)
  assert.equal((await put({ private_only: null, max_channels_per_client: 1 })).status, 204)
  const jr1 = s.send('realtime:c1', 'phx_join', joinCfg(), '1')
  assert.equal((await s.next((x) => x.ref === jr1, 20000)).payload.status, 'ok')
  const jr2 = s.send('realtime:c2', 'phx_join', joinCfg(), '2')
  const f2 = await s.next((x) => x.ref === jr2, 20000)
  assert.equal(f2.payload.status, 'error'); assert.match(f2.payload.response.reason, /^TooManyChannels/)
  assert.equal((await put({ max_channels_per_client: null })).status, 204)
  s.close()
})
