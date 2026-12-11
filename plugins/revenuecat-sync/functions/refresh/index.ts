// POST: read the signed-in user's entitlements from the RevenueCat REST API
// (GET {api_base}/v1/subscribers/{user id}) and store them. Use it after a
// purchase or a restore, when the app should not wait for the webhook. Needs
// the secret REVENUECAT_API_KEY. The gateway checks the JWT and adds CORS.
import postgres from 'npm:postgres@3.4.5'
import { SyncError, syncSubscriber } from './sync.ts'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 20 })
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

function claims(req: Request): Record<string, unknown> {
  const auth = req.headers.get('authorization')
  const token = auth ? auth.replace(/^Bearer\s+/i, '') : req.headers.get('apikey') ?? ''
  const part = token.split('.')[1] ?? ''
  try {
    return JSON.parse(atob(part.replace(/-/g, '+').replace(/_/g, '/').padEnd(Math.ceil(part.length / 4) * 4, '=')))
  } catch {
    return {}
  }
}

Deno.serve(async (req) => {
  const c = claims(req)
  if (c.role !== 'authenticated' || typeof c.sub !== 'string' || !UUID.test(c.sub)) {
    return reply(401, { error: 'sign in first: this needs the JWT of a user' })
  }
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  try {
    return reply(200, await syncSubscriber(sql, c.sub))
  } catch (e) {
    if (e instanceof SyncError) return reply(e.status, { error: e.message })
    throw e
  }
})
