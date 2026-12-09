// Realtime scenarios shared by the differential test. Every scenario drives
// real realtime-js clients and returns what they received, normalised so two
// servers can be compared. See realtime-diff.test.mjs.
import { randomUUID } from 'node:crypto'

const password = 'Passw0rd!e2e-rt-diff'

export async function realtimeScenarios({ srv, proj, mode, stamp, createClient, psql, sleep }) {
  const out = {}
  const clients = []
  const names = new Map() // uuid -> label, for normalisation
  const opts = (extra = {}) => ({ auth: { persistSession: false, autoRefreshToken: false }, ...extra })
  const mk = (key = proj.anonKey, extra = {}) => {
    const c = createClient(proj.url, key, opts(extra))
    clients.push(c)
    return c
  }

  /** Replace ids and times so two runs compare equal. Keys are sorted: the order of JSON keys carries no meaning. */
  const sortKeys = (v) => {
    if (Array.isArray(v)) return v.map(sortKeys)
    if (v && typeof v === 'object') return Object.fromEntries(Object.keys(v).sort().map((k) => [k, sortKeys(v[k])]))
    return v
  }
  const norm = (v) => {
    let s = JSON.stringify(sortKeys(v))
    for (const [id, label] of names) s = s.split(id).join(label)
    s = s.replace(/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/g, '<uuid>')
    s = s.replace(/\d{4}-\d\d-\d\dT[\d:.]+(Z|[+-]\d\d:\d\d)/g, '<ts>')
    s = s.replace(/expired \d+ seconds ago/g, 'expired N seconds ago')
    s = s.replace(/x{200,}/g, (m) => `<x*${m.length}>`)
    return JSON.parse(s)
  }

  /**
   * Run a scenario on a row level security table again when it times out. The Elixir server reads the slot with
   * realtime.list_changes (not the settled variant), so a row that is still invisible while its commit is being
   * finished can be dropped by the policy check; the built-in server uses list_changes_sync and does not.
   */
  async function retried(label, fn) {
    for (let attempt = 1; ; attempt++) {
      try { return await fn() } catch (e) {
        if (attempt >= 3) throw e
        console.log(`# ${label}: attempt ${attempt} failed (${String(e.message).slice(0, 120)}); again`)
        psql(proj.ref, 'truncate public.d_rls')
      }
    }
  }

  function inbox() {
    const items = []
    const waiters = []
    return {
      items,
      push(x) { items.push(x); waiters.splice(0).forEach((w) => w()) },
      async until(pred, ms = 15000) {
        const end = Date.now() + ms
        for (;;) {
          const hit = items.find(pred)
          if (hit) return hit
          const left = end - Date.now()
          if (left <= 0) throw new Error(`timeout; got ${JSON.stringify(items).slice(0, 2000)}`)
          await new Promise((r) => { waiters.push(r); setTimeout(r, left) })
        }
      },
      async count(n, ms = 15000) {
        const end = Date.now() + ms
        while (items.length < n) {
          const left = end - Date.now()
          if (left <= 0) throw new Error(`timeout waiting for ${n}; got ${JSON.stringify(items).slice(0, 2000)}`)
          await new Promise((r) => { waiters.push(r); setTimeout(r, left) })
        }
      },
    }
  }

  /** Subscribe and wait for SUBSCRIBED (and, with postgres_changes, for the system "ok"). */
  function subscribe(ch, { cdc = false, ms = 30000 } = {}) {
    const sys = inbox()
    ch.on('system', {}, (p) => sys.push(p))
    return new Promise((resolve, reject) => {
      let last = ''
      const t = setTimeout(() => reject(new Error(`subscribe timeout on ${ch.topic}: ${last}`)), ms)
      ch.subscribe(async (status, err) => {
        if (status === 'SUBSCRIBED') {
          try {
            if (cdc) await sys.until((p) => p.extension === 'postgres_changes' && p.status === 'ok', ms)
            clearTimeout(t)
            resolve({ ch, sys })
          } catch (e) { clearTimeout(t); reject(e) }
        }
        if (status === 'CHANNEL_ERROR' || status === 'TIMED_OUT') last = `${status} ${err?.message ?? ''}`
      })
    })
  }

  let nonce = 0
  const user = async (label) => {
    const c = mk()
    const email = `diff-${label}-${mode}-${stamp}-${++nonce}@example.com`
    const { data, error } = await c.auth.signUp({ email, password })
    if (error) throw error
    names.set(data.user.id, `<${label}>`)
    await c.realtime.setAuth(data.session.access_token)
    return { client: c, id: data.user.id, token: data.session.access_token }
  }

  // ---- schema (once) and warm-up ------------------------------------------------------------
  if (psql(proj.ref, "select to_regclass('public.d_items') is not null").trim() !== 't') {
    psql(proj.ref, `
      create table public.d_items (id int primary key, v text, n int, tags text[], j jsonb);
      create table public.d_full (id int primary key, a text, b text);
      alter table public.d_full replica identity full;
      create table public.d_rls (id int primary key, owner uuid not null, v text);
      alter table public.d_rls enable row level security;
      create policy d_rls_read on public.d_rls for select to authenticated using (owner = auth.uid());
      create policy d_rls_all on public.d_rls for all to service_role using (true);
      grant select on public.d_rls to authenticated;
      create table public.d_nopk (a int, b text);
      create table public.d_unpub (id int primary key);
      create table public.d_probe (id serial primary key, note text);
      create table public.d_bc (id int primary key, v text);
      alter publication supabase_realtime add table public.d_items, public.d_full, public.d_rls, public.d_nopk, public.d_probe, public.d_bc;
      create policy d_priv_read on realtime.messages for select to authenticated
        using (realtime.topic() like 'priv-%' and extension in ('broadcast', 'presence'));
      create policy d_priv_write on realtime.messages for insert to authenticated
        with check (realtime.topic() like 'priv-w%' and extension in ('broadcast', 'presence'));
      create function public.d_bc_trg() returns trigger language plpgsql security definer as $$
      begin
        perform realtime.broadcast_changes('priv-db', tg_op, tg_op, tg_table_name, tg_table_schema, new, old);
        return null;
      end $$;
      create trigger d_bc_t after insert or update or delete on public.d_bc for each row execute function public.d_bc_trg();
    `)
    await sleep(1500)
  }
  psql(proj.ref, `truncate public.d_items, public.d_full, public.d_rls, public.d_nopk, public.d_bc; delete from public.d_probe;`)

  // The first subscriber of a cold container tenant can miss rows for a few seconds
  // (a known gap of the Elixir server). Probe until one arrives.
  {
    const svc = mk(proj.serviceKey)
    const got = inbox()
    const { ch } = await subscribe(svc.channel(`warm-${stamp}`).on('postgres_changes', { event: 'INSERT', schema: 'public', table: 'd_probe' }, (p) => got.push(p)), { cdc: true })
    let ok = false
    for (let i = 0; i < 40 && !ok; i++) {
      psql(proj.ref, `insert into public.d_probe(note) values ('probe')`)
      try { await got.until(() => true, 800); ok = true } catch { /* not yet */ }
    }
    if (!ok) throw new Error('postgres_changes never became ready')
    await svc.removeChannel(ch)
  }

  const svc = mk(proj.serviceKey)

  // 1. postgres_changes: INSERT, UPDATE, DELETE, column types, old record rules (default identity).
  {
    const got = inbox()
    const { ch } = await subscribe(svc.channel('cdc-basic')
      .on('postgres_changes', { event: '*', schema: 'public', table: 'd_items' }, (p) => got.push(p)), { cdc: true })
    psql(proj.ref, `insert into public.d_items values (1, 'one', 10, '{a,b}', '{"k":[1,2]}'), (2, 'two', null, null, null);`)
    psql(proj.ref, `update public.d_items set v = 'uno', n = 11 where id = 1;`)
    psql(proj.ref, `delete from public.d_items where id = 2;`)
    await got.count(4)
    await sleep(300)
    out.cdcBasic = norm(got.items.map(({ commit_timestamp, ...rest }) => ({ ...rest, has_ts: !!commit_timestamp })))
    await svc.removeChannel(ch)
  }

  // 2. replica identity full: old contains the whole row.
  {
    const got = inbox()
    const { ch } = await subscribe(svc.channel('cdc-full')
      .on('postgres_changes', { event: '*', schema: 'public', table: 'd_full' }, (p) => got.push(p)), { cdc: true })
    psql(proj.ref, `insert into public.d_full values (1, 'x', 'y'); update public.d_full set a = 'z' where id = 1; delete from public.d_full where id = 1;`)
    await got.count(3)
    out.cdcReplicaFull = norm(got.items.map(({ commit_timestamp, ...rest }) => rest))
    await svc.removeChannel(ch)
  }

  // 3. filters: every operator on one channel; each binding keeps its own list.
  {
    psql(proj.ref, 'truncate public.d_items')
    const filters = ['n=eq.3', 'n=neq.3', 'n=lt.3', 'n=lte.3', 'n=gt.3', 'n=gte.3', 'n=in.(1,5)', 'v=eq."a,b"', 'n=not.eq.3', 'n=not.in.(1,5)', 'v=like.t%', 'v=ilike.T%', 'v=is.null', 'n=gt.1,n=lt.5', 'id=eq.4']
    const buckets = Object.fromEntries(filters.map((f) => [f, []]))
    let ch = svc.channel('cdc-filters')
    for (const f of filters) {
      ch = ch.on('postgres_changes', { event: '*', schema: 'public', table: 'd_items', filter: f }, (p) => buckets[f].push(`${p.eventType}:${p.new?.id ?? p.old?.id}`))
    }
    await subscribe(ch, { cdc: true })
    psql(proj.ref, `
      insert into public.d_items(id, v, n) values (1,'t1',1),(2,'a,b',2),(3,'T3',3),(4,null,4),(5,'t5',5),(6,'x',6);
      update public.d_items set v = 'T3x' where id = 3;
      delete from public.d_items where id = 4;`)
    await sleep(2500)
    out.cdcFilters = norm(buckets)
    await svc.removeChannel(ch)
  }

  // 4. event filter on the binding: INSERT only, and UPDATE only.
  {
    psql(proj.ref, 'truncate public.d_items')
    const ins = inbox(); const upd = inbox()
    const { ch } = await subscribe(svc.channel('cdc-events')
      .on('postgres_changes', { event: 'INSERT', schema: 'public', table: 'd_items' }, (p) => ins.push(p.eventType + ':' + p.new.id))
      .on('postgres_changes', { event: 'UPDATE', schema: 'public', table: 'd_items' }, (p) => upd.push(p.eventType + ':' + p.new.id)), { cdc: true })
    psql(proj.ref, `insert into public.d_items(id, v) values (20, 'a'); update public.d_items set v = 'b' where id = 20; delete from public.d_items where id = 20;`)
    await ins.count(1); await upd.count(1)
    await sleep(500)
    out.cdcEventFilter = { ins: ins.items, upd: upd.items }
    await svc.removeChannel(ch)
  }

  // 5. RLS per subscriber: A and B see their own rows, anon sees nothing, service sees all.
  await retried('cdcRls', async () => {
    const A = await user('A'); const B = await user('B')
    const seen = { A: inbox(), B: inbox(), anon: inbox(), service: inbox() }
    const sub = async (client, who, key) => subscribe(client.channel(`cdc-rls-${who}`)
      .on('postgres_changes', { event: '*', schema: 'public', table: 'd_rls' }, (p) => seen[who].push(`${p.eventType}:${p.new?.id ?? p.old?.id}:${p.new?.owner ?? ''}:${p.new?.v ?? ''}`)), { cdc: true })
    const anon = mk()
    const chans = await Promise.all([sub(A.client, 'A'), sub(B.client, 'B'), sub(anon, 'anon'), sub(svc, 'service')])
    try {
      // One statement at a time, each seen before the next. The server checks the policy when it reads the
      // slot, so a row that is deleted again meanwhile would be dropped; that depends on timing, not on the mode.
      psql(proj.ref, `insert into public.d_rls values (1, '${A.id}', 'a1'), (2, '${B.id}', 'b1'), (3, '${A.id}', 'a2');`)
      await seen.service.count(3); await seen.A.count(2); await seen.B.count(1)
      psql(proj.ref, `update public.d_rls set v = 'a1x' where id = 1;`)
      await seen.service.count(4); await seen.A.count(3)
      psql(proj.ref, `delete from public.d_rls where id = 3;`)
      await seen.service.count(5); await seen.A.count(4); await seen.B.count(2)
      await sleep(800)
      out.cdcRls = norm(Object.fromEntries(Object.entries(seen).map(([k, v]) => [k, v.items])))
    } finally {
      for (const { ch } of chans) await ch.unsubscribe()
    }
  })

  // 6. a table without primary key, and tables that are not published.
  {
    const nopk = inbox(); const sys = []
    const c1 = svc.channel('cdc-nopk').on('postgres_changes', { event: 'INSERT', schema: 'public', table: 'd_nopk' }, (p) => nopk.push({ type: p.eventType, errors: p.errors, new: p.new }))
    await subscribe(c1, { cdc: true })
    psql(proj.ref, `insert into public.d_nopk values (1, 'x');`)
    await nopk.count(1)
    out.cdcNoPk = norm(nopk.items)
    await svc.removeChannel(c1)

    for (const [label, binding] of [
      ['unpublished', { event: '*', schema: 'public', table: 'd_unpub' }],
      ['missing table', { event: '*', schema: 'public', table: 'does_not_exist' }],
      ['bad column', { event: '*', schema: 'public', table: 'd_items', filter: 'nocol=eq.1' }],
    ]) {
      const c = svc.channel(`cdc-bad-${label.replace(/\W/g, '')}`).on('postgres_changes', binding, () => {})
      const s = inbox()
      c.on('system', {}, (p) => s.push(p))
      await new Promise((resolve, reject) => {
        const t = setTimeout(() => reject(new Error('no SUBSCRIBED')), 30000)
        c.subscribe((st) => { if (st === 'SUBSCRIBED') { clearTimeout(t); resolve() } })
      })
      const msg = await s.until((p) => p.status === 'error')
      sys.push({ label, extension: msg.extension, status: msg.status, message: msg.message.replace(/\s+Exception:.*$/, '') })
      await svc.removeChannel(c)
    }
    out.cdcBadBindings = sys
  }

  // 7. broadcast: self and ack, json shapes, unicode, binary, REST, two protocol versions.
  for (const vsn of ['2.0.0', '1.0.0']) {
    const room = `bc-${vsn}`
    const mkv = () => mk(proj.anonKey, { realtime: { vsn } })
    const a = mkv(); const b = mkv()
    const inA = inbox(); const inB = inbox()
    const chA = a.channel(room, { config: { broadcast: { self: true, ack: true } } }).on('broadcast', { event: '*' }, (m) => inA.push(m))
    const chB = b.channel(room, { config: { broadcast: { self: false } } }).on('broadcast', { event: '*' }, (m) => inB.push(m))
    await Promise.all([subscribe(chA), subscribe(chB)])
    const acks = []
    const payloads = [{ n: 1 }, { s: 'héllo 🌍', nested: { a: [1, 2, { b: null }] } }, [1, 2, 3], { big: 'x'.repeat(100000) }, { bool: true, num: 1.5, neg: -2 }]
    for (const [i, p] of payloads.entries()) acks.push(await chA.send({ type: 'broadcast', event: `e${i}`, payload: p }))
    acks.push(await chB.send({ type: 'broadcast', event: 'from-b', payload: { who: 'b' } }))
    await inB.count(payloads.length); await inA.count(payloads.length + 1)
    let bin = null
    if (vsn === '2.0.0') {
      acks.push(await chA.send({ type: 'broadcast', event: 'bin', payload: new Uint8Array([1, 2, 3, 250]).buffer }))
      await inB.count(payloads.length + 1)
      const m = inB.items.find((x) => x.event === 'bin')
      bin = m && Array.from(new Uint8Array(m.payload))
    }
    // HTTP: batch endpoint with an apikey and with a user token, and the one-message form.
    const post = (path, body, ct = 'application/json') => fetch(`${proj.url}/realtime/v1${path}`, { method: 'POST', headers: { apikey: proj.anonKey, authorization: `Bearer ${proj.anonKey}`, 'content-type': ct }, body: typeof body === 'string' ? body : JSON.stringify(body) })
    const r1 = await post('/api/broadcast', { messages: [{ topic: room, event: 'rest', payload: { via: 'batch' } }] })
    await inB.until((m) => m.event === 'rest')
    const r2 = await fetch(`${proj.url}/realtime/v1/api/broadcast`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: '{}' })
    const r3 = await post('/api/broadcast', { messages: [] })
    out[`broadcast ${vsn}`] = norm({
      acks,
      statuses: [r1.status, r2.status, r3.status],
      a: inA.items.map((m) => [m.event, m.type, m.payload instanceof ArrayBuffer ? 'binary' : m.payload]),
      b: inB.items.map((m) => [m.event, m.type, m.payload instanceof ArrayBuffer ? 'binary' : m.payload]),
      bin,
    })
    await a.removeChannel(chA); await b.removeChannel(chB)
  }

  // 8. presence: state, join, leave, update, sync.
  {
    const room = 'presence-room'
    const a = mk(); const b = mk()
    const evA = inbox(); const evB = inbox()
    const chA = a.channel(room, { config: { presence: { key: 'ua' } } })
      .on('presence', { event: 'sync' }, () => evA.push(['sync', Object.keys(chA.presenceState()).sort()]))
      .on('presence', { event: 'join' }, (p) => evA.push(['join', p.key, p.newPresences.map(({ presence_ref, ...x }) => x), p.currentPresences.length]))
      .on('presence', { event: 'leave' }, (p) => evA.push(['leave', p.key, p.leftPresences.map(({ presence_ref, ...x }) => x)]))
    await subscribe(chA)
    const tracks = [await chA.track({ name: 'Ann' })]
    const chB = b.channel(room, { config: { presence: { key: 'ub', enabled: true } } })
      .on('presence', { event: 'sync' }, () => evB.push(['sync', Object.keys(chB.presenceState()).sort()]))
    await subscribe(chB)
    tracks.push(await chB.track({ name: 'Bob', n: 1 }))
    await evA.until((e) => e[0] === 'join' && e[1] === 'ub')
    tracks.push(await chB.track({ name: 'Bobby', n: 2 }))
    await evA.until((e) => e[0] === 'join' && e[2][0]?.name === 'Bobby')
    tracks.push(await chB.untrack())
    await evA.until((e) => e[0] === 'leave' && e[2][0]?.name === 'Bobby')
    await sleep(300)
    out.presence = norm({ tracks, a: evA.items, bState: Object.keys(chB.presenceState()) })
    await a.removeChannel(chA); await b.removeChannel(chB)
  }

  // 9. private channels: authorised join, refused join, database broadcasts, write rights.
  {
    const A = await user('PA')
    const anon = mk()
    const priv = inbox()
    const { ch: chA } = await subscribe(A.client.channel('priv-1', { config: { private: true } })
      .on('broadcast', { event: '*' }, (m) => priv.push(m)))
    const pub = inbox()
    const { ch: chPub } = await subscribe(mk().channel('priv-1').on('broadcast', { event: '*' }, (m) => pub.push(m)))
    psql(proj.ref, `
      select realtime.send('{"a": 1}'::jsonb, 'dbsend', 'priv-1', true);
      select realtime.send('{"public": true}'::jsonb, 'dbpub', 'priv-1', false);
      insert into realtime.messages (topic, extension, event, payload, private) values ('priv-1', 'broadcast', 'direct', '{"c": 3}', true);`)
    await priv.count(2); await pub.until((m) => m.event === 'dbpub')
    await sleep(400)

    // broadcast_changes from a trigger, to a private channel.
    const bc = inbox()
    const { ch: chBc } = await subscribe(A.client.channel('priv-db', { config: { private: true } }).on('broadcast', { event: '*' }, (m) => bc.push(m)))
    psql(proj.ref, `insert into public.d_bc values (1, 'x'); update public.d_bc set v = 'y' where id = 1; delete from public.d_bc where id = 1;`)
    await bc.count(3)

    // Refused: a topic without a read policy, and an anon user.
    const refusals = []
    for (const [label, client, topic] of [['no-policy', A.client, 'secret-room'], ['anon', anon, 'priv-1']]) {
      const c = client.channel(topic, { config: { private: true } })
      const r = await new Promise((resolve) => {
        const t = setTimeout(() => resolve(['timeout']), 25000)
        c.subscribe((st, err) => { if (st === 'CHANNEL_ERROR') { clearTimeout(t); resolve([st, err?.message]) } })
      })
      refusals.push([label, ...r])
      await client.removeChannel(c)
    }

    // Write rights: priv-w1 may be written to by A; priv-1 may not (read only).
    const reader = await user('PB')
    const rw = inbox()
    const { ch: chR } = await subscribe(reader.client.channel('priv-w1', { config: { private: true } }).on('broadcast', { event: '*' }, (m) => rw.push(m)))
    const { ch: chW } = await subscribe(A.client.channel('priv-w1', { config: { private: true, broadcast: { ack: true } } }))
    const sendOk = await chW.send({ type: 'broadcast', event: 'w', payload: { ok: 1 } })
    await rw.count(1)
    const { ch: chRo } = await subscribe(A.client.channel('priv-ro', { config: { private: true, broadcast: { ack: true } } }))
    const sendRo = await chRo.send({ type: 'broadcast', event: 'w', payload: { ok: 0 } })
    // Presence write is refused on a channel without a presence write policy... priv-w1 allows it.
    const trackOk = await chW.track({ x: 1 })
    // HTTP batch broadcast to private topics: allowed on priv-w1, silently dropped on priv-ro.
    const httpPost = (messages) => fetch(`${proj.url}/realtime/v1/api/broadcast`, { method: 'POST', headers: { apikey: proj.anonKey, authorization: `Bearer ${A.token}`, 'content-type': 'application/json' }, body: JSON.stringify({ messages }) })
    const roGot = inbox()
    const { ch: chRo2 } = await subscribe(reader.client.channel('priv-ro', { config: { private: true } }).on('broadcast', { event: '*' }, (m) => roGot.push(m.event)))
    const httpStatuses = [(await httpPost([{ topic: 'priv-w1', event: 'http-ok', payload: { h: 1 }, private: true }])).status, (await httpPost([{ topic: 'priv-ro', event: 'http-denied', payload: {}, private: true }])).status]
    await rw.until((m) => m.event === 'http-ok')
    await sleep(500)
    out.private = norm({
      priv: priv.items.map((m) => [m.event, m.type, m.payload, m.meta ? Object.keys(m.meta) : null]),
      publicGot: pub.items.map((m) => [m.event, m.payload]),
      changes: bc.items.map((m) => [m.event, m.payload]),
      refusals, sendOk, sendRo, trackOk, httpStatuses, roGot: roGot.items,
      rw: rw.items.map((m) => [m.event, m.payload]),
    })
    for (const c of [chA, chPub, chBc, chR, chW, chRo, chRo2]) await c.unsubscribe()
  }

  // 10. tokens: invalid, expired, wrong signature at join; a bad refresh closes the channel.
  {
    const errors = []
    const now = Math.floor(Date.now() / 1000)
    const b64 = (o) => Buffer.from(JSON.stringify(o)).toString('base64url')
    const { createHmac } = await import('node:crypto')
    const sign = (claims, secret) => {
      const h = b64({ alg: 'HS256', typ: 'JWT' }); const p = b64(claims)
      return `${h}.${p}.${createHmac('sha256', secret).update(`${h}.${p}`).digest('base64url')}`
    }
    const tokens = {
      garbage: 'garbage',
      expired: sign({ role: 'anon', exp: now - 120 }, proj.jwtSecret),
      'wrong secret': sign({ role: 'anon', exp: now + 600 }, 'not-the-secret'),
      'no role': sign({ exp: now + 600 }, proj.jwtSecret),
    }
    for (const [label, token] of Object.entries(tokens)) {
      const c = mk()
      await c.realtime.setAuth(token)
      const ch = c.channel(`tok-${label.replace(/\W/g, '')}`)
      const r = await new Promise((resolve) => {
        const t = setTimeout(() => resolve(['timeout']), 25000)
        ch.subscribe((st, err) => { if (st === 'CHANNEL_ERROR') { clearTimeout(t); resolve([st, err?.message]) } })
      })
      errors.push([label, ...r])
      await c.removeChannel(ch)
    }
    // A refresh with a bad token: system error, then the channel is closed.
    const c = mk()
    const sys = inbox(); const closed = inbox()
    const ch = c.channel('tok-refresh').on('system', {}, (p) => sys.push(p))
    await subscribe(ch)
    ch.subscribe((st) => { if (st === 'CLOSED') closed.push(st) })
    await c.realtime.setAuth('garbage')
    out.tokens = norm({ errors, refreshSystem: await sys.until((p) => p.status === 'error').then(({ channel, extension, status, message }) => ({ channel, extension, status, message })) })
    await c.removeChannel(ch)
  }

  // 11. a refreshed token changes who is "me" for row level security.
  await retried('cdcTokenRefresh', async () => {
    const A = await user('RA'); const B = await user('RB')
    const got = inbox()
    const c = mk()
    await c.realtime.setAuth(A.token)
    const { ch } = await subscribe(c.channel('cdc-refresh')
      .on('postgres_changes', { event: 'INSERT', schema: 'public', table: 'd_rls' }, (p) => got.push(`${p.new.id}:${p.new.owner}`)), { cdc: true })
    psql(proj.ref, `insert into public.d_rls values (100, '${A.id}', 'for A'), (101, '${B.id}', 'for B');`)
    await got.count(1)
    const before = [...got.items]
    await c.realtime.setAuth(B.token)
    // The Elixir server applies the new claims a moment later (it varies from run to run).
    // Write rows of B until one arrives: from then on the subscription belongs to B.
    let switched = false
    for (let i = 0; i < 30 && !switched; i++) {
      psql(proj.ref, `insert into public.d_rls values (${200 + i}, '${B.id}', 'probe B');`)
      try { await got.until((x) => x.startsWith(`${200 + i}:`), 700); switched = true } catch { /* not yet */ }
    }
    await sleep(500)
    psql(proj.ref, `insert into public.d_rls values (300, '${A.id}', 'for A after'), (301, '${B.id}', 'for B after');`)
    await got.until((x) => x.startsWith('301:'))
    await sleep(1500)
    // Probes (ids 2xx) only tell when the switch happened; they are not part of the comparison.
    out.cdcTokenRefresh = norm({ before, switched, after: got.items.slice(before.length).filter((x) => !x.startsWith('2')) })
    await c.removeChannel(ch)
  })

  // 12. leave and rejoin the same topic: no duplicate events.
  {
    psql(proj.ref, 'truncate public.d_items')
    const got = inbox()
    const mkch = () => svc.channel('cdc-rejoin').on('postgres_changes', { event: 'INSERT', schema: 'public', table: 'd_items' }, (p) => got.push(p.new.id))
    const first = (await subscribe(mkch(), { cdc: true })).ch
    await svc.removeChannel(first)
    const second = (await subscribe(mkch(), { cdc: true })).ch
    psql(proj.ref, `insert into public.d_items(id) values (300);`)
    await got.count(1)
    await sleep(800)
    out.cdcRejoin = got.items
    await svc.removeChannel(second)
  }

  // 13. a column list (select) on the binding, and a schema-wide binding without a table.
  {
    psql(proj.ref, 'truncate public.d_items, public.d_full')
    const sel = inbox(); const wide = inbox()
    const { ch } = await subscribe(svc.channel('cdc-select')
      .on('postgres_changes', { event: '*', schema: 'public', table: 'd_items', select: ['v'] }, (p) => sel.push({ type: p.eventType, new: p.new, old: p.old }))
      .on('postgres_changes', { event: 'INSERT', schema: 'public' }, (p) => wide.push(`${p.table}:${p.new.id}`)), { cdc: true })
    psql(proj.ref, `insert into public.d_items(id, v, n) values (400, 'sel', 5); update public.d_items set v = 'sel2', n = 6 where id = 400; insert into public.d_full values (401, 'a', 'b');`)
    await sel.count(2); await wide.count(2)
    await sleep(500)
    out.cdcSelectAndSchemaWide = norm({ select: sel.items, wide: wide.items.sort() })
    await svc.removeChannel(ch)
  }

  for (const c of clients) {
    try { await c.removeAllChannels(); await c.realtime.disconnect() } catch { /* ignore */ }
  }
  return out
}
