// Called by the cron job deliver (every 10 seconds), never by a client:
// /functions/v1/fcm-push-deliver answers 404. It sends the notifications that
// queue_push queued, at most 20 per run, with the same code as send (push.ts).
// A row that fails three times (or has a bad input) is marked failed.
import postgres from 'npm:postgres@3.4.5'
import { HttpError, parseInput, send } from './push.ts'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 20 })
const BATCH = 20
const MAX_ATTEMPTS = 3

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

Deno.serve(async (req) => {
  await req.text()
  let sent = 0, failed = 0
  try {
    for (let i = 0; i < BATCH; i++) {
      // One row per transaction: a parallel run skips the locked row.
      const done = await sql.begin(async (tx) => {
        const [row] = await tx`select id, user_ids, title, body, data, attempts from plugin_fcm_push.outbox
          where status = 'queued' order by id limit 1 for update skip locked`
        if (!row) return false
        try {
          await send(tx as unknown as typeof sql, parseInput({ user_ids: row.user_ids, title: row.title, body: row.body, data: row.data }))
          await tx`update plugin_fcm_push.outbox set status = 'sent', attempts = attempts + 1, error = '', done_at = now() where id = ${row.id}`
          sent++
        } catch (e) {
          const msg = e instanceof Error ? e.message.slice(0, 300) : 'error'
          // The service account is missing or broken: keep the row for the next run, stop this one.
          if (e instanceof HttpError && e.status === 503) throw e
          const final = (e instanceof HttpError && e.status === 400) || row.attempts + 1 >= MAX_ATTEMPTS
          await tx`update plugin_fcm_push.outbox set attempts = attempts + 1, error = ${msg},
            status = ${final ? 'failed' : 'queued'}, done_at = ${final ? new Date() : null} where id = ${row.id}`
          failed++
        }
        return true
      })
      if (!done) break
    }
  } catch (e) {
    if (e instanceof HttpError) return reply(e.status, { error: e.message, sent, failed })
    console.error('fcm-push deliver: error', (e as Error).name)
    return reply(500, { error: 'delivery failed', sent, failed })
  }
  return reply(200, { sent, failed })
})
