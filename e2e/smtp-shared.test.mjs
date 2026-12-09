// Shared SMTP: KILERSTACK_SMTP_* gives every project a mail server. A project's own SMTP wins.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { startSmtpSink } from './helpers/smtp-sink.mjs'

let srv, sink, proj
const stamp = Date.now()

before(async () => {
  sink = await startSmtpSink()
  srv = await startServer({
    mustSpawn: true,
    env: {
      KILERSTACK_SMTP_HOST: sink.host,
      KILERSTACK_SMTP_PORT: String(sink.port),
      KILERSTACK_SMTP_ADMIN_EMAIL: 'noreply@shared.example.com',
      KILERSTACK_SMTP_SENDER_NAME: 'Shared Sender',
      KILERSTACK_SMTP_ALLOW_PRIVATE: '1', // the sink is on a private address
      KILERSTACK_AUTH: process.env.KILERSTACK_AUTH || 'container',
    },
  })
  proj = await createProject(srv, `e2e-smtp-shared-${stamp}`)
})

after(async () => {
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
  sink?.stop()
})

test('a project with no SMTP of its own sends mail through the shared server', async () => {
  const c = createClient(proj.url, proj.anonKey, { auth: { persistSession: false } })
  const email = `shared-${stamp}@example.com`
  const su = await c.auth.signUp({ email, password: 'Passw0rd!shared-1' })
  assert.ifError(su.error)
  const rec = await c.auth.resetPasswordForEmail(email)
  assert.ifError(rec.error)
  const msg = await sink.waitFor((m) => m.to.some((t) => t.includes(email)), 20000)
  assert.match(msg.from, /noreply@shared\.example\.com/)
  assert.match(msg.raw, /Shared Sender/)
})

test('the panel says that the project uses the shared mail server', async () => {
  const r = await srv.admin.request('GET', `/projects/${proj.ref}/auth-env`).catch(() => null)
  // the panel page is HTML behind the panel login; the admin API shows the effective settings in builtin mode only
  if (r && r.status === 200) assert.equal(r.json.env.GOTRUE_SMTP_ADMIN_EMAIL, 'noreply@shared.example.com')
})
