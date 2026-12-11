// Called by the cron job worker (every 10 seconds), never by a client:
// /functions/v1/jobs-worker answers 404. It claims the due jobs of the queues
// that have a target (FOR UPDATE SKIP LOCKED, at most batch_size), POSTs each
// one to its target with a signature, and records the result: a 2xx answer
// completes the job, anything else fails the run (retry with backoff, or dead).
//
// The request: POST <target>, JSON {id, queue, payload, attempt}, headers
//   x-jobs-signature: t=<unix seconds>,v1=<hex HMAC-SHA256 of "<t>.<body>" with SIGNING_SECRET>
//   apikey and authorization (the anon key) for a function of this project.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 3, prepare: false, idle_timeout: 20 })
const PARALLEL = 5
const BUDGET_MS = 90_000

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

const setting = (key: string) => (Deno.env.get(`PLUGIN_JOBS_SETTING_${key.toUpperCase()}`) ?? '').trim()
const hex = (b: ArrayBuffer) => [...new Uint8Array(b)].map((x) => x.toString(16).padStart(2, '0')).join('')

async function sign(secret: string, t: number, body: string): Promise<string> {
  const key = await crypto.subtle.importKey('raw', new TextEncoder().encode(secret), { name: 'HMAC', hash: 'SHA-256' }, false, ['sign'])
  return hex(await crypto.subtle.sign('HMAC', key, new TextEncoder().encode(`${t}.${body}`)))
}

type Job = { id: number | string; queue: string; payload: unknown; attempts: number; target: string; timeout_seconds: number }

// run sends one job and answers null (done) or the error of the run.
async function run(job: Job, secret: string): Promise<string | null> {
  const local = job.target.startsWith('/')
  const base = (Deno.env.get('SUPABASE_URL') ?? '').replace(/\/+$/, '')
  const url = local ? base + job.target : job.target
  const body = JSON.stringify({ id: Number(job.id), queue: job.queue, payload: job.payload, attempt: job.attempts })
  const t = Math.floor(Date.now() / 1000)
  const headers: Record<string, string> = { 'content-type': 'application/json', 'x-jobs-signature': `t=${t},v1=${await sign(secret, t, body)}` }
  if (local) {
    const anon = Deno.env.get('SUPABASE_ANON_KEY') ?? ''
    headers.apikey = anon
    headers.authorization = `Bearer ${anon}`
  }
  try {
    const r = await fetch(url, { method: 'POST', headers, body, redirect: 'manual', signal: AbortSignal.timeout(job.timeout_seconds * 1000) })
    const text = (await r.text().catch(() => '')).slice(0, 300)
    return r.status >= 200 && r.status < 300 ? null : `HTTP ${r.status}: ${text}`
  } catch (e) {
    const err = e as Error
    if (err.name === 'TimeoutError') return `no answer in ${job.timeout_seconds} s`
    // A host that is not on the net: list: Deno says "Requires net access to ...".
    return `${err.name}: ${err.message}`.slice(0, 300)
  }
}

Deno.serve(async (req) => {
  await req.text()
  const secret = Deno.env.get('PLUGIN_JOBS_SIGNING_SECRET') ?? ''
  if (!secret) return reply(503, { error: 'set the secret SIGNING_SECRET: jobs with a target wait until then' })
  const batch = Math.min(100, Math.max(1, Number(setting('batch_size')) || 20))
  const started = Date.now()
  let done = 0, failed = 0
  try {
    while (Date.now() - started < BUDGET_MS) {
      // The lease covers the request timeout and a margin; reap frees it if this run dies.
      const jobs = await sql<Job[]>`select t.id, t.queue, t.payload, t.attempts, q.target, q.timeout_seconds
        from plugin_jobs.take(null, ${batch}, 120) t join plugin_jobs.queues q on q.name = t.queue`
      if (!jobs.length) break
      let next = 0
      await Promise.all(Array.from({ length: Math.min(PARALLEL, jobs.length) }, async () => {
        while (next < jobs.length) {
          const job = jobs[next++]
          const err = await run(job, secret)
          if (err === null) {
            await sql`update plugin_jobs.jobs set status = 'done', locked_until = null, last_error = '', finished_at = now(), updated_at = now()
              where id = ${job.id} and status = 'running'`
            done++
          } else {
            await sql`select plugin_jobs.retry_or_die(${job.id}, ${err})`
            failed++
          }
        }
      }))
      if (jobs.length < batch) break
    }
  } catch (e) {
    console.error('jobs worker: error', (e as Error).message)
    return reply(500, { error: 'the worker failed', done, failed })
  }
  return reply(200, { done, failed })
})
