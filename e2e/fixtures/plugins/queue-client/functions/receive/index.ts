// A push target of jobs: checks x-jobs-signature with the shared secret and
// stores the job. {"fail": true} in the payload answers 500.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 1, prepare: false })

Deno.serve(async (req) => {
  const body = await req.text()
  const sig = Object.fromEntries((req.headers.get('x-jobs-signature') ?? '').split(',').map((p) => p.split('=') as [string, string]))
  const key = await crypto.subtle.importKey('raw', new TextEncoder().encode(Deno.env.get('PLUGIN_QUEUE_CLIENT_SIGNING_SECRET') ?? ''),
    { name: 'HMAC', hash: 'SHA-256' }, false, ['verify'])
  const mac = Uint8Array.from((sig.v1 ?? '').match(/../g) ?? [], (h) => parseInt(h, 16))
  const ok = Math.abs(Date.now() / 1000 - Number(sig.t)) < 300 &&
    await crypto.subtle.verify('HMAC', key, mac, new TextEncoder().encode(`${sig.t}.${body}`))
  if (!ok) return new Response('bad signature', { status: 401 })
  const job = JSON.parse(body)
  await sql`insert into plugin_queue_client.received (job_id, attempt, payload) values (${job.id}, ${job.attempt}, ${sql.json(job.payload)})`
  if (job.payload?.fail) return new Response('asked to fail', { status: 500 })
  return new Response('ok')
})
