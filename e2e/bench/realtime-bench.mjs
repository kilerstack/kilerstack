// Realtime load check: memory with N subscribers and event latency.
//
//   KILERSTACK_INSTANCE=rtm KILERSTACK_PORT_RANGE=59000-59999 \
//     node bench/realtime-bench.mjs [subscribers=1000] [samples=100]
//
// A kilerstack server must already run (any KILERSTACK_REALTIME mode). The script creates a project,
// opens N WebSockets that each join a channel with a postgres_changes binding, a broadcast
// and presence, then measures:
//   - memory: the Realtime container (docker stats) or, in builtin mode, the RSS of the kilerstack process
//   - latency: time from "row insert sent" (PostgREST) to the postgres_changes event, and from a
//     REST broadcast to the broadcast event, on a separate measuring socket.
// It prints one JSON object and deletes the project.
import { execFileSync } from 'node:child_process'
import { startServer, createProject, deleteProject, psql } from '../helpers/server.mjs'
import { INSTANCE, PORT } from '../helpers/env.mjs'

const N = Number(process.argv[2] || 1000)
const SAMPLES = Number(process.argv[3] || 100)
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

function rssMiB(pid) {
  return Number(execFileSync('ps', ['-o', 'rss=', '-p', String(pid)], { encoding: 'utf8' }).trim()) / 1024
}
function serverPid() {
  const out = execFileSync('lsof', ['-ti', `tcp:${PORT}`, '-sTCP:LISTEN'], { encoding: 'utf8' }).trim().split('\n')
  return Number(out[0])
}
function containerMiB() {
  try {
    const out = execFileSync('docker', ['stats', '--no-stream', '--format', '{{.MemUsage}}', `ks-${INSTANCE}-realtime`], { encoding: 'utf8' }).trim()
    const m = /^([\d.]+)(KiB|MiB|GiB)/.exec(out)
    return m ? Number(m[1]) * { KiB: 1 / 1024, MiB: 1, GiB: 1024 }[m[2]] : null
  } catch { return null }
}

const srv = await startServer()
const st = (await srv.admin.request('GET', '/realtime')).json
const mode = st.mode ?? 'container'
const pid = serverPid()
const proj = await createProject(srv, `bench-${Date.now()}`)
try {
  // Raise the tenant limits: the defaults allow 500 users and 200 joins per second.
  await srv.admin.request('PUT', `/projects/${proj.ref}/realtime/settings`, { max_concurrent_users: 5000, max_joins_per_second: 5000, max_events_per_second: 5000 })
  psql(proj.ref, `create table public.bench_t (id bigint primary key, sent_at bigint);
    alter publication supabase_realtime add table public.bench_t; grant select, insert on public.bench_t to anon;`)
  await sleep(1000)
  const wsBase = proj.url.replace(/^http/, 'ws') + '/realtime/v1/websocket'
  const idle = { mode, kilerstack_rss_mib: rssMiB(pid), container_mib: containerMiB() }

  const open = (i, vsn = '2.0.0') => new Promise((resolve, reject) => {
    const ws = new WebSocket(`${wsBase}?apikey=${proj.anonKey}&vsn=${vsn}`)
    ws.binaryType = 'arraybuffer'
    let ref = 0
    const t = setTimeout(() => reject(new Error(`socket ${i} not subscribed`)), 60000)
    const info = { ws, events: [] }
    ws.onopen = () => ws.send(JSON.stringify(['1', String(++ref), `realtime:bench-${i % 20}`, 'phx_join', {
      config: { broadcast: { self: false, ack: false }, presence: { key: `k${i}`, enabled: true }, private: false,
        postgres_changes: [{ event: 'INSERT', schema: 'public', table: 'bench_t' }] },
      access_token: proj.anonKey }]))
    ws.onmessage = (e) => {
      if (typeof e.data !== 'string') { info.events.push({ t: performance.now(), kind: 'binary' }); return }
      const m = JSON.parse(e.data)
      if (m[3] === 'phx_reply' && m[0] === '1' && m[1] === '1') { if (m[4].status === 'ok') { clearTimeout(t); resolve(info) } else reject(new Error(JSON.stringify(m[4]))) }
      else info.events.push({ t: performance.now(), kind: m[3], payload: m[4] })
    }
    ws.onerror = (e) => reject(new Error(`socket ${i}: ${e.message ?? 'error'}`))
  })

  const socks = []
  const t0 = performance.now()
  for (let i = 0; i < N; i += 50) {
    socks.push(...(await Promise.all(Array.from({ length: Math.min(50, N - i) }, (_, k) => open(i + k)))))
  }
  const joinSeconds = (performance.now() - t0) / 1000
  await sleep(3000)
  const loaded = { kilerstack_rss_mib: rssMiB(pid), container_mib: containerMiB() }

  // Latency on a measuring socket (also one of the N, in a topic of its own).
  const meter = await open(N + 1)
  const lat = { cdc: [], broadcast: [], insert: [] }
  const seen = new Map()
  meter.ws.addEventListener('message', (e) => {
    if (typeof e.data !== 'string') return
    const m = JSON.parse(e.data)
    if (m[3] === 'postgres_changes') {
      const id = m[4]?.data?.record?.id
      if (seen.has(id)) lat.cdc.push(performance.now() - seen.get(id))
    }
  })
  const key = { apikey: proj.anonKey, authorization: `Bearer ${proj.anonKey}`, 'content-type': 'application/json' }
  for (let i = 1; i <= SAMPLES; i++) {
    seen.set(i, performance.now())
    const r = await fetch(`${proj.url}/rest/v1/bench_t`, { method: 'POST', headers: key, body: JSON.stringify({ id: i, sent_at: Date.now() }) })
    if (r.status !== 201) throw new Error(`insert ${i}: ${r.status}`)
    lat.insert.push(performance.now() - seen.get(i))
    await sleep(120)
  }
  await sleep(1500)
  // Broadcast latency over REST to the meter's topic.
  const bcast = new Map()
  meter.ws.addEventListener('message', (e) => {
    let payload
    if (typeof e.data === 'string') {
      const m = JSON.parse(e.data)
      if (m[3] !== 'broadcast') return
      payload = m[4]?.payload
    } else {
      // vsn 2.0.0 user broadcast: [4, topicLen, eventLen, metaLen, enc, topic, event, meta, payload]
      const v = new DataView(e.data)
      if (v.getUint8(0) !== 4 || v.getUint8(4) !== 1) return
      const off = 5 + v.getUint8(1) + v.getUint8(2) + v.getUint8(3)
      payload = JSON.parse(new TextDecoder().decode(e.data.slice(off)))
    }
    if (bcast.has(payload?.i)) lat.broadcast.push(performance.now() - bcast.get(payload.i))
  })
  for (let i = 1; i <= SAMPLES; i++) {
    bcast.set(i, performance.now())
    await fetch(`${proj.url}/realtime/v1/api/broadcast`, { method: 'POST', headers: key, body: JSON.stringify({ messages: [{ topic: `bench-${(N + 1) % 20}`, event: 'b', payload: { i } }] }) })
    await sleep(60)
  }
  await sleep(1000)
  const q = (a, p) => { const s = [...a].sort((x, y) => x - y); return s.length ? +s[Math.min(s.length - 1, Math.floor(s.length * p))].toFixed(1) : null }
  const stat = (a) => ({ n: a.length, p50_ms: q(a, 0.5), p95_ms: q(a, 0.95), max_ms: q(a, 1) })
  // Fan-out check: every subscriber on the meter's topic and the others got the insert events.
  const got = socks.filter((s) => s.events.some((e) => e.kind === 'postgres_changes')).length
  console.log(JSON.stringify({ mode, subscribers: N, join_seconds: +joinSeconds.toFixed(1), idle, loaded, subscribers_with_events: got, latency: { insert_request: stat(lat.insert), postgres_changes_from_request: stat(lat.cdc), broadcast_rest_to_socket: stat(lat.broadcast) } }, null, 1))
  for (const s of [...socks, meter]) try { s.ws.close() } catch { /* ignore */ }
} finally {
  await deleteProject(srv, proj.ref).catch(() => {})
  await srv.stop()
}
process.exit(0)
