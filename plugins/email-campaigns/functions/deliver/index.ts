// Called by the cron job deliver (every minute), never by a client: /functions/v1/email-campaigns-deliver
// answers 404. It sends at most per_minute mails of approved campaigns over one SMTP connection.
//
// Each person gets a campaign at most once. A row is claimed (committed) before its mail goes out. A clear
// "not now" from the server queues it again; a connection that breaks after the text is out does not.
import postgres from 'npm:postgres@3.4.5'
import { buildMessage, configProblems, isEmail, setting, Smtp, SmtpError, unsubscribeURL } from './mail.ts'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 20 })
const BUDGET_MS = 90_000
const MAX_ATTEMPTS = 3
const PAUSE_AFTER = 5 // failures in a row: something is wrong with the campaign or the account

const reply = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })

Deno.serve(async (req) => {
  await req.text()
  const started = Date.now()
  let sent = 0, failed = 0, inARow = 0
  let smtp: Smtp | undefined
  try {
    await sql`select plugin_email_campaigns.tidy()`
    const [{ due }] = await sql`select plugin_email_campaigns.due() as due`
    if (!due) return reply(200, { sent, failed })
    const problems = configProblems()
    if (problems.length) return reply(503, { error: problems.join(' ') })

    const max = Math.min(100, Math.max(1, Number(setting('per_minute')) || 30))
    while (sent + failed < max && Date.now() - started < BUDGET_MS) {
      smtp ??= await Smtp.open() // before the claim: a dead server touches no row
      const [r] = await sql`select * from plugin_email_campaigns.claim()`
      if (!r) break
      try {
        if (!isEmail(r.email)) throw new SmtpError('the address is not valid', 550)
        const message = buildMessage({ to: r.email, subject: r.subject, html: r.html, unsubscribe: await unsubscribeURL(sql, Number(r.id), r.user_id, r.locale) })
        await smtp.send(setting('from_email'), r.email, message)
        await sql`update plugin_email_campaigns.recipients set status = 'sent', sent_at = now() where id = ${r.id}`
        sent++
        inARow = 0
      } catch (e) {
        if (!(e instanceof SmtpError)) throw e // a database error: tidy() settles the row
        const status = e.maybeSent ? 'unknown' : e.code >= 500 || r.attempts >= MAX_ATTEMPTS ? 'failed' : 'queued'
        // The server may repeat the address in its answer; the log keeps none.
        const error = e.message.replaceAll(r.email, '[address]').slice(0, 300)
        await sql`update plugin_email_campaigns.recipients set status = ${status}, error = ${error}, next_at = now() + interval '10 minutes' where id = ${r.id}`
        failed++
        smtp.close() // the session state is unclear: start a new one
        smtp = undefined
        if (++inARow >= PAUSE_AFTER) {
          await sql`update plugin_email_campaigns.campaigns set status = 'paused', pause_reason = ${`${PAUSE_AFTER} mails in a row failed: ${error}`}
            where id = ${r.campaign_id} and status = 'sending'`
          break
        }
      }
    }
    await sql`select plugin_email_campaigns.tidy()`
  } catch (e) {
    const msg = (e as Error).message
    console.error('email-campaigns deliver:', e instanceof SmtpError ? msg : (e as Error).name)
    return reply(e instanceof SmtpError ? 502 : 500, { error: msg.slice(0, 300), sent, failed })
  } finally {
    smtp?.close()
  }
  return reply(200, { sent, failed })
})
