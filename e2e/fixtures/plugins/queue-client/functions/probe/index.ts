// POST {queue, payload}: enqueue through the export of jobs with this plugin's
// login, then try what the login may not do. Answers one line per try.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 1, prepare: false })

async function attempt(q: () => PromiseLike<readonly unknown[]>): Promise<string> {
  try {
    const rows = await q()
    return 'ok ' + JSON.stringify(rows[0] ?? null)
  } catch (e) {
    return 'error ' + (e as { code?: string }).code
  }
}

Deno.serve(async (req) => {
  const b = await req.json()
  const out = {
    enqueue: await attempt(() => sql`select plugin_jobs.enqueue(${String(b.queue)}, ${sql.json(b.payload ?? {})}) as id`),
    read_table: await attempt(() => sql`select count(*) from plugin_jobs.jobs`),
    internal_fn: await attempt(() => sql`select plugin_jobs.retry_or_die(1, 'x')`),
  }
  return new Response(JSON.stringify(out), { headers: { 'content-type': 'application/json' } })
})
