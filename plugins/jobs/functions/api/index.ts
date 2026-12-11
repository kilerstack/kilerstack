// The queue over HTTP for server code, service_role key only. POST {action, ...}:
//   {action: "enqueue", queue, payload?, run_at?, max_attempts?}   -> {id}
//   {action: "claim", queue, limit?, lease_seconds?}               -> {jobs: [{id, queue, payload, attempts, max_attempts}]}
//   {action: "complete", id}                                       -> {ok}
//   {action: "fail", id, error?}                                   -> {status: "queued" | "dead" | null}
//   {action: "set_queue", name, target?, max_attempts?, backoff_seconds?, timeout_seconds?, paused?} -> {queue}
// SQL callers use the exports (enqueue, claim, complete, fail) instead.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 3, prepare: false, idle_timeout: 20 })

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

function roleOf(req: Request): unknown {
  const auth = req.headers.get('authorization')
  const token = auth ? auth.replace(/^Bearer\s+/i, '') : req.headers.get('apikey') ?? ''
  const part = token.split('.')[1] ?? ''
  try {
    return JSON.parse(atob(part.replace(/-/g, '+').replace(/_/g, '/').padEnd(Math.ceil(part.length / 4) * 4, '='))).role
  } catch {
    return null
  }
}

class Bad extends Error {}

const int = (v: unknown, name: string, min: number, max: number): number | null => {
  if (v === undefined || v === null) return null
  if (!Number.isInteger(v) || (v as number) < min || (v as number) > max) throw new Bad(`${name} must be a whole number from ${min} to ${max}`)
  return v as number
}
const idOf = (v: unknown) => {
  if (!Number.isSafeInteger(v) || (v as number) < 1) throw new Bad('id must be a job id')
  return v as number
}

async function run(b: Record<string, unknown>) {
  switch (b.action) {
    case 'enqueue': {
      if (b.run_at !== undefined && (typeof b.run_at !== 'string' || isNaN(Date.parse(b.run_at)))) throw new Bad('run_at must be an ISO time')
      const [{ id }] = await sql`select plugin_jobs.enqueue(${String(b.queue ?? '')}, ${b.payload === undefined ? null : sql.json(b.payload as never)},
        ${b.run_at ?? null}::timestamptz, ${int(b.max_attempts, 'max_attempts', 1, 50)}) as id`
      return { id: Number(id) }
    }
    case 'claim': {
      if (typeof b.queue !== 'string') throw new Bad('queue is required')
      const jobs = await sql`select * from plugin_jobs.claim(${b.queue}, ${int(b.limit, 'limit', 1, 100) ?? 1}, ${int(b.lease_seconds, 'lease_seconds', 1, 3600) ?? 300})`
      return { jobs: jobs.map((j) => ({ ...j, id: Number(j.id) })) }
    }
    case 'complete': {
      const [{ ok }] = await sql`select plugin_jobs.complete(${idOf(b.id)}) as ok`
      return { ok }
    }
    case 'fail': {
      if (b.error !== undefined && typeof b.error !== 'string') throw new Bad('error must be text')
      const [{ status }] = await sql`select plugin_jobs.fail(${idOf(b.id)}, ${(b.error as string) ?? ''}) as status`
      return { status }
    }
    case 'set_queue': {
      if (typeof b.name !== 'string' || !/^[a-z][a-z0-9_.-]{0,62}$/.test(b.name)) throw new Bad('name must match [a-z][a-z0-9_.-]{0,62}')
      if (b.target !== undefined && typeof b.target !== 'string') throw new Bad('target must be text')
      if (b.paused !== undefined && typeof b.paused !== 'boolean') throw new Bad('paused must be true or false')
      const v = {
        target: (b.target as string | undefined) ?? null, max_attempts: int(b.max_attempts, 'max_attempts', 1, 50),
        backoff_seconds: int(b.backoff_seconds, 'backoff_seconds', 1, 86400), timeout_seconds: int(b.timeout_seconds, 'timeout_seconds', 1, 60),
        paused: (b.paused as boolean | undefined) ?? null,
      }
      const [q] = await sql`insert into plugin_jobs.queues (name, target, max_attempts, backoff_seconds, timeout_seconds, paused)
        values (${b.name}, coalesce(${v.target}, ''), coalesce(${v.max_attempts}::int, 5), coalesce(${v.backoff_seconds}::int, 30),
          coalesce(${v.timeout_seconds}::int, 30), coalesce(${v.paused}::boolean, false))
        on conflict (name) do update set target = coalesce(${v.target}, queues.target),
          max_attempts = coalesce(${v.max_attempts}::int, queues.max_attempts), backoff_seconds = coalesce(${v.backoff_seconds}::int, queues.backoff_seconds),
          timeout_seconds = coalesce(${v.timeout_seconds}::int, queues.timeout_seconds), paused = coalesce(${v.paused}::boolean, queues.paused),
          updated_at = now()
        returning *`
      return { queue: q }
    }
    default:
      throw new Bad('action must be enqueue, claim, complete, fail or set_queue')
  }
}

Deno.serve(async (req) => {
  if (roleOf(req) !== 'service_role') return reply(403, { error: 'this function needs the service_role key' })
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  let body
  try {
    body = JSON.parse(await req.text())
  } catch {
    return reply(400, { error: 'the body is not valid JSON' })
  }
  if (!body || typeof body !== 'object' || Array.isArray(body)) return reply(400, { error: 'the body must be a JSON object' })
  try {
    return reply(200, await run(body))
  } catch (e) {
    if (e instanceof Bad) return reply(400, { error: e.message })
    const err = e as { code?: string; message?: string; constraint_name?: string }
    if (err.code === '22023') return reply(400, { error: err.message })
    if (err.code === '23514') return reply(400, { error: `a value is out of range (${err.constraint_name ?? 'check'})` })
    console.error('jobs api: database error', err.message)
    return reply(500, { error: 'the queue could not be changed' })
  }
})
