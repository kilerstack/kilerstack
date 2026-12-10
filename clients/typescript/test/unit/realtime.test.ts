import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createClient } from '../../src/index.js'
import type { SubscribeStatus, WebSocketLike } from '../../src/index.js'
import { KEY, URL_, mockFetch, sessionBody, sleep } from './mock.js'

interface Frame { topic: string; event: string; payload: any; ref: string | null; join_ref: string | null }

/** A scripted server. `handle` may answer a frame; the default answers joins, heartbeats, leaves, track and broadcast. */
function fake(opts: { handle?: (f: Frame, s: any) => boolean | void; autoOpen?: boolean; ignoreHeartbeat?: boolean } = {}) {
  const sockets: Sock[] = []
  class Sock implements WebSocketLike {
    readyState = 0
    onopen: WebSocketLike['onopen'] = null
    onclose: WebSocketLike['onclose'] = null
    onerror: WebSocketLike['onerror'] = null
    onmessage: WebSocketLike['onmessage'] = null
    sent: Frame[] = []
    constructor(readonly url: string) {
      sockets.push(this)
      if (opts.autoOpen !== false) setTimeout(() => this.open(), 1)
    }
    open() {
      this.readyState = 1
      this.onopen?.({})
    }
    send(data: string) {
      const f = JSON.parse(data) as Frame
      this.sent.push(f)
      if (opts.handle?.(f, this)) return
      this.auto(f)
    }
    reply(f: Frame, status = 'ok', response: unknown = {}) {
      this.push({ topic: f.topic, event: 'phx_reply', payload: { status, response }, ref: f.ref, join_ref: f.join_ref })
    }
    push(f: Partial<Frame>) {
      setTimeout(() => this.onmessage?.({ data: JSON.stringify({ ref: null, join_ref: null, ...f }) }), 0)
    }
    private auto(f: Frame) {
      if (f.event === 'heartbeat') return opts.ignoreHeartbeat ? undefined : this.reply(f)
      if (f.event === 'phx_join') return this.reply(f, 'ok', { postgres_changes: (f.payload.config.postgres_changes as object[]).map((p, i) => ({ ...p, id: 100 + i })) })
      if (f.event === 'phx_leave') {
        this.reply(f)
        return this.push({ topic: f.topic, event: 'phx_close', payload: {} })
      }
      if (f.event === 'presence' || f.event === 'broadcast') return this.reply(f)
    }
    close(code?: number, reason?: string) {
      if (this.readyState === 3) return
      this.readyState = 3
      this.onclose?.({ code, reason })
    }
    sentEvents() {
      return this.sent.map((x) => x.event)
    }
  }
  return { Sock, sockets }
}

const mk = (transport: new (u: string) => WebSocketLike, realtime: Record<string, unknown> = {}, fetch?: any) =>
  createClient(URL_, KEY, { fetch: fetch ?? mockFetch(() => ({ json: {} })).fetch, auth: { autoRefreshToken: false }, realtime: { transport, ...realtime } })

const subscribe = (ch: ReturnType<ReturnType<typeof mk>['channel']>) =>
  new Promise<SubscribeStatus>((resolve) => ch.subscribe((s) => (s === 'SUBSCRIBED' || s === 'CHANNEL_ERROR' || s === 'TIMED_OUT') && resolve(s)))

test('subscribe opens the socket with apikey and vsn, then joins with the config', async () => {
  const { Sock, sockets } = fake()
  const c = mk(Sock)
  const ch = c.channel('room-1', { broadcast: { self: true, ack: true }, presence: { key: 'me' }, private: true })
  ch.on('postgres_changes', { event: '*', schema: 'public', table: 'items' }, () => {})
  assert.equal(await subscribe(ch), 'SUBSCRIBED')
  const u = new URL(sockets[0]!.url)
  assert.equal(u.protocol, 'ws:')
  assert.equal(u.pathname, '/p/abc123/realtime/v1/websocket')
  assert.equal(u.searchParams.get('apikey'), KEY)
  assert.equal(u.searchParams.get('vsn'), '1.0.0')
  const join = sockets[0]!.sent.find((f) => f.event === 'phx_join')!
  assert.equal(join.topic, 'realtime:room-1')
  assert.deepEqual(join.payload.config, {
    broadcast: { ack: true, self: true },
    presence: { key: 'me', enabled: false },
    postgres_changes: [{ event: '*', schema: 'public', table: 'items' }],
    private: true,
  })
  assert.equal(join.payload.access_token, KEY)
  await c.close()
})

test('the same name gives the same channel', () => {
  const { Sock } = fake()
  const c = mk(Sock)
  assert.equal(c.channel('a'), c.channel('a'))
  assert.notEqual(c.channel('a'), c.channel('b'))
  assert.equal(c.getChannels().length, 2)
})

test('broadcast: receive by event name and with *, send with ack', async () => {
  const { Sock, sockets } = fake()
  const c = mk(Sock)
  const got: unknown[] = []
  const all: string[] = []
  const ch = c.channel('b', { broadcast: { ack: true } })
    .on('broadcast', { event: 'ping' }, (m) => got.push(m.payload))
    .on('broadcast', { event: '*' }, (m) => all.push(m.event))
  await subscribe(ch)
  sockets[0]!.push({ topic: 'realtime:b', event: 'broadcast', payload: { type: 'broadcast', event: 'ping', payload: { n: 1 } } })
  sockets[0]!.push({ topic: 'realtime:b', event: 'broadcast', payload: { type: 'broadcast', event: 'other', payload: {} } })
  await sleep(20)
  assert.deepEqual(got, [{ n: 1 }])
  assert.deepEqual(all, ['ping', 'other'])
  assert.equal(await ch.send({ type: 'broadcast', event: 'ping', payload: { n: 2 } }), 'ok')
  const out = sockets[0]!.sent.find((f) => f.event === 'broadcast')!
  assert.deepEqual(out.payload, { type: 'broadcast', event: 'ping', payload: { n: 2 } })
  assert.ok(out.ref)
  await c.close()
})

test('send without ack does not wait; a server error is reported with ack', async () => {
  const { Sock, sockets } = fake({ handle: (f, s) => { if (f.event === 'broadcast') { s.reply(f, 'error', { reason: 'denied' }); return true } } })
  const c = mk(Sock)
  const quiet = c.channel('q')
  await subscribe(quiet)
  assert.equal(await quiet.send({ type: 'broadcast', event: 'x' }), 'ok')
  const loud = c.channel('l', { broadcast: { ack: true } })
  await subscribe(loud)
  assert.equal(await loud.send({ type: 'broadcast', event: 'x' }), 'error')
  assert.equal(sockets.length, 1)
  await c.close()
})

test('send on a channel that is not joined goes over HTTP', async () => {
  const m = mockFetch(() => ({ status: 202 }))
  const { Sock } = fake()
  const c = mk(Sock, {}, m.fetch)
  const r = await c.channel('http-room', { private: false }).send({ type: 'broadcast', event: 'e', payload: { a: 1 } })
  assert.equal(r, 'ok')
  assert.equal(m.calls[0]!.url, `${URL_}/realtime/v1/api/broadcast`)
  assert.deepEqual(m.calls[0]!.body, { messages: [{ topic: 'http-room', event: 'e', payload: { a: 1 }, private: false }] })
  assert.equal(m.calls[0]!.headers.apikey, KEY)
  const bad = mockFetch(() => ({ status: 401 }))
  assert.equal(await mk(Sock, {}, bad.fetch).channel('x').send({ type: 'broadcast', event: 'e' }), 'error')
})

test('presence: state, join, leave and sync', async () => {
  const { Sock, sockets } = fake()
  const c = mk(Sock)
  const joins: any[] = []
  const leaves: any[] = []
  let syncs = 0
  const ch = c.channel('p', { presence: { key: 'u1' } })
    .on('presence', { event: 'sync' }, () => syncs++)
    .on('presence', { event: 'join' }, (p) => joins.push(p))
    .on('presence', { event: 'leave' }, (p) => leaves.push(p))
  await subscribe(ch)
  assert.equal(sockets[0]!.sent.find((f) => f.event === 'phx_join')!.payload.config.presence.enabled, true)
  const s = sockets[0]!
  s.push({ topic: 'realtime:p', event: 'presence_state', payload: { u2: { metas: [{ phx_ref: 'r1', name: 'B' }] } } })
  await sleep(10)
  assert.deepEqual(ch.presenceState(), { u2: [{ presence_ref: 'r1', name: 'B' }] })
  assert.equal(syncs, 1)
  s.push({ topic: 'realtime:p', event: 'presence_diff', payload: { joins: { u3: { metas: [{ phx_ref: 'r2', name: 'C' }] } }, leaves: {} } })
  await sleep(10)
  assert.deepEqual(Object.keys(ch.presenceState()).sort(), ['u2', 'u3'])
  assert.equal(joins[0].key, 'u3')
  assert.deepEqual(joins[0].newPresences, [{ presence_ref: 'r2', name: 'C' }])
  s.push({ topic: 'realtime:p', event: 'presence_diff', payload: { joins: {}, leaves: { u2: { metas: [{ phx_ref: 'r1', name: 'B' }] } } } })
  await sleep(10)
  assert.deepEqual(Object.keys(ch.presenceState()), ['u3'])
  assert.equal(leaves[0].key, 'u2')
  assert.equal(leaves[0].leftPresences[0].name, 'B')
  assert.equal(syncs, 3)
  assert.equal(await ch.track({ name: 'me' }), 'ok')
  const tr = s.sent.find((f) => f.event === 'presence')!
  assert.deepEqual(tr.payload, { type: 'presence', event: 'track', payload: { name: 'me' } })
  assert.equal(await ch.untrack(), 'ok')
  assert.deepEqual(s.sent.filter((f) => f.event === 'presence').at(-1)!.payload, { type: 'presence', event: 'untrack' })
  await c.close()
})

test('track before the channel is joined returns error', async () => {
  const { Sock } = fake()
  assert.equal(await mk(Sock).channel('x').track({ a: 1 }), 'error')
})

test('postgres_changes: events reach the binding whose id the server sent', async () => {
  const { Sock, sockets } = fake()
  const c = mk(Sock)
  const all: any[] = []
  const ins: any[] = []
  const ch = c.channel('db')
    .on('postgres_changes', { event: '*', schema: 'public', table: 'items' }, (p) => all.push(p))
    .on('postgres_changes', { event: 'INSERT', schema: 'public', table: 'items', filter: 'id=eq.7' }, (p) => ins.push(p))
  await subscribe(ch)
  const data = (type: string) => ({ schema: 'public', table: 'items', commit_timestamp: 't', type, record: type === 'DELETE' ? undefined : { id: 7 }, old_record: type === 'INSERT' ? undefined : { id: 7 }, errors: null, columns: [] })
  sockets[0]!.push({ topic: 'realtime:db', event: 'postgres_changes', payload: { ids: [100, 101], data: data('INSERT') } })
  sockets[0]!.push({ topic: 'realtime:db', event: 'postgres_changes', payload: { ids: [100], data: data('UPDATE') } })
  sockets[0]!.push({ topic: 'realtime:db', event: 'postgres_changes', payload: { ids: [100], data: data('DELETE') } })
  await sleep(20)
  assert.equal(all.length, 3)
  assert.equal(ins.length, 1)
  assert.deepEqual(all.map((p) => p.eventType), ['INSERT', 'UPDATE', 'DELETE'])
  assert.deepEqual(all[0].new, { id: 7 })
  assert.deepEqual(all[0].old, {})
  assert.deepEqual(all[2].new, {})
  assert.deepEqual(all[2].old, { id: 7 })
  assert.equal(all[0].table, 'items')
  await c.close()
})

test('postgres_changes listeners cannot be added after subscribe', async () => {
  const { Sock } = fake()
  const c = mk(Sock)
  const ch = c.channel('late')
  await subscribe(ch)
  assert.throws(() => ch.on('postgres_changes', { event: '*', schema: 'public', table: 't' }, () => {}), /before subscribe/)
  await c.close()
})

test('a system error for postgres_changes reaches the status callback', async () => {
  const { Sock, sockets } = fake()
  const c = mk(Sock)
  const seen: [string, string | undefined][] = []
  const ch = c.channel('sys').on('postgres_changes', { event: '*', schema: 'public', table: 'nope' }, () => {})
  ch.subscribe((s, e) => seen.push([s, e?.message]))
  await sleep(30)
  sockets[0]!.push({ topic: 'realtime:sys', event: 'system', payload: { status: 'error', extension: 'postgres_changes', message: 'Unable to subscribe to changes' } })
  await sleep(20)
  assert.deepEqual(seen.at(-1), ['CHANNEL_ERROR', 'Unable to subscribe to changes'])
  await c.close()
})

test('a refused join reports CHANNEL_ERROR with the reason', async () => {
  const { Sock } = fake({ handle: (f, s) => { if (f.event === 'phx_join') { s.reply(f, 'error', { reason: 'InvalidJWTToken: Token has expired 5 seconds ago' }); return true } } })
  const c = mk(Sock)
  let err: Error | undefined
  const st = await new Promise<SubscribeStatus>((r) => c.channel('bad').subscribe((s, e) => { err = e; r(s) }))
  assert.equal(st, 'CHANNEL_ERROR')
  assert.match(err!.message, /Token has expired/)
  await c.close()
})

test('a join with no reply times out', async () => {
  const { Sock } = fake({ handle: (f) => f.event === 'phx_join' })
  const c = mk(Sock, { timeoutMs: 40, reconnectDelaysMs: [10000] })
  assert.equal(await subscribe(c.channel('slow')), 'TIMED_OUT')
  await c.close()
})

test('unsubscribe sends phx_leave and the status becomes CLOSED', async () => {
  const { Sock, sockets } = fake()
  const c = mk(Sock)
  const seen: string[] = []
  const ch = c.channel('lv')
  ch.subscribe((s) => seen.push(s))
  await sleep(30)
  assert.equal(await ch.unsubscribe(), 'ok')
  assert.ok(sockets[0]!.sentEvents().includes('phx_leave'))
  assert.deepEqual(seen, ['SUBSCRIBED', 'CLOSED'])
  await c.close()
})

test('removeChannel and removeAllChannels leave and close the socket', async () => {
  const { Sock, sockets } = fake()
  const c = mk(Sock)
  const a = c.channel('a')
  const b = c.channel('b')
  await subscribe(a)
  await subscribe(b)
  assert.equal(await c.removeChannel(a), 'ok')
  assert.equal(c.getChannels().length, 1)
  assert.equal(sockets[0]!.readyState, 1)
  await c.removeAllChannels()
  assert.equal(c.getChannels().length, 0)
  assert.equal(sockets[0]!.readyState, 3)
})

test('heartbeat is sent on the phoenix topic', async () => {
  const { Sock, sockets } = fake()
  const c = mk(Sock, { heartbeatIntervalMs: 20 })
  await subscribe(c.channel('h'))
  await sleep(70)
  const hb = sockets[0]!.sent.filter((f) => f.event === 'heartbeat')
  assert.ok(hb.length >= 2)
  assert.equal(hb[0]!.topic, 'phoenix')
  await c.close()
})

test('a heartbeat with no answer closes the socket and the client reconnects and rejoins', async () => {
  let first = true
  const { Sock, sockets } = fake({ handle: (f) => { if (f.event === 'heartbeat' && first) return true } })
  const c = mk(Sock, { heartbeatIntervalMs: 20, reconnectDelaysMs: [10] })
  const seen: string[] = []
  const ch = c.channel('re')
  ch.subscribe((s) => seen.push(s))
  await sleep(30)
  await sleep(80) // two heartbeat ticks: the first gets no answer, the second closes the socket
  first = false
  await sleep(150)
  assert.ok(sockets.length >= 2, 'a second socket opened')
  assert.equal(sockets.at(-1)!.sent.filter((f) => f.event === 'phx_join').length, 1, 'the channel joined again')
  assert.ok(seen.includes('CHANNEL_ERROR'))
  assert.equal(seen.at(-1), 'SUBSCRIBED')
  await c.close()
})

test('a socket the server closes triggers a reconnect with backoff', async () => {
  const { Sock, sockets } = fake()
  const c = mk(Sock, { reconnectDelaysMs: [15, 15] })
  const ch = c.channel('x')
  await subscribe(ch)
  sockets[0]!.close(1006, 'gone')
  await sleep(120)
  assert.equal(sockets.length, 2)
  assert.equal(ch.state, 'joined')
  await c.close()
})

test('setAuth sends the token to joined channels; the join uses it', async () => {
  const { Sock, sockets } = fake()
  const c = mk(Sock)
  await c.realtime.setAuth('user-token-1')
  const ch = c.channel('auth')
  await subscribe(ch)
  assert.equal(sockets[0]!.sent.find((f) => f.event === 'phx_join')!.payload.access_token, 'user-token-1')
  await c.realtime.setAuth('user-token-2')
  const at = sockets[0]!.sent.find((f) => f.event === 'access_token')!
  assert.deepEqual(at.payload, { access_token: 'user-token-2' })
  await c.close()
})

test('the client passes the session token to realtime after sign-in', async () => {
  const s = sessionBody()
  const m = mockFetch(() => ({ json: s }))
  const { Sock, sockets } = fake()
  const c = mk(Sock, {}, m.fetch)
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  await subscribe(c.channel('s'))
  assert.equal(sockets[0]!.sent.find((f) => f.event === 'phx_join')!.payload.access_token, s.access_token)
  await c.close()
})

test('https maps to wss and host mode keeps the path', async () => {
  const { Sock, sockets } = fake()
  const c = createClient('https://abc123.base.example.com', KEY, { realtime: { transport: Sock }, auth: { autoRefreshToken: false } })
  await subscribe(c.channel('w'))
  const u = new URL(sockets[0]!.url)
  assert.equal(`${u.protocol}//${u.host}${u.pathname}`, 'wss://abc123.base.example.com/realtime/v1/websocket')
  await c.close()
})

test('a socket that cannot open gives CHANNEL_ERROR', async () => {
  const { Sock } = fake({ autoOpen: false })
  class Refuse extends Sock {
    constructor(u: string) {
      super(u)
      setTimeout(() => this.close(1006, 'refused'), 1)
    }
  }
  const c = mk(Refuse, { reconnectDelaysMs: [10000] })
  assert.equal(await subscribe(c.channel('n')), 'CHANNEL_ERROR')
  await c.close()
})

test('no WebSocket in the runtime gives a clear error', async () => {
  const saved = (globalThis as any).WebSocket
  ;(globalThis as any).WebSocket = undefined
  try {
    const c = createClient(URL_, KEY, { auth: { autoRefreshToken: false } })
    let err: Error | undefined
    c.channel('z').subscribe((_s, e) => { err = e })
    await sleep(20)
    assert.match(err?.message ?? '', /no WebSocket/)
  } finally {
    ;(globalThis as any).WebSocket = saved
  }
})
