// The app calls the model through this function with the user's JWT; the app never holds the provider key.
// POST {messages, system?, max_tokens?, model?} -> {id, model, content, stop_reason, usage, quota}
// Limits: the body size (max_request_kb), the fields, the models of allowed_models, and a daily quota per user
// (requests and tokens; 429). Only text content is passed on. The usage log keeps tokens, never text.
import postgres from 'npm:postgres@3.4.5'
import { call, type Message } from './provider.ts'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 3, prepare: false, idle_timeout: 20 })
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const setting = (key: string) => (Deno.env.get(`PLUGIN_LLM_PROXY_SETTING_${key.toUpperCase()}`) ?? '').trim()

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

class Bad extends Error {}

function models(): { list: string[]; fallback: string } {
  const list = (setting('allowed_models') || 'claude-opus-5-5,claude-sonnet-5-5,claude-haiku-5-5').split(',').map((s) => s.trim()).filter(Boolean)
  return { list, fallback: setting('default_model') || list[0] }
}

function parse(b: Record<string, unknown>) {
  const m = models()
  const model = b.model === undefined ? m.fallback : b.model
  if (typeof model !== 'string' || !m.list.includes(model)) throw new Bad(`model must be one of ${m.list.join(', ')}`)
  const maxOut = Math.max(1, Number(setting('max_output_tokens')) || 4096)
  const maxTokens = b.max_tokens === undefined ? maxOut : b.max_tokens
  if (!Number.isInteger(maxTokens) || (maxTokens as number) < 1 || (maxTokens as number) > maxOut) throw new Bad(`max_tokens must be 1-${maxOut}`)
  if (b.system !== undefined && (typeof b.system !== 'string' || b.system.length > 20000)) throw new Bad('system must be text of at most 20000 characters')
  if (!Array.isArray(b.messages) || b.messages.length < 1 || b.messages.length > 100) throw new Bad('messages must be a list of 1-100 messages')
  const messages: Message[] = b.messages.map((x: unknown, i: number) => {
    const msg = x as Record<string, unknown>
    if (!msg || (msg.role !== 'user' && msg.role !== 'assistant')) throw new Bad(`messages[${i}].role must be user or assistant`)
    if (typeof msg.content === 'string' && msg.content.length > 0) return { role: msg.role, content: msg.content }
    if (Array.isArray(msg.content) && msg.content.length > 0 &&
      msg.content.every((c) => c && typeof c === 'object' && c.type === 'text' && typeof c.text === 'string' && Object.keys(c).length === 2)) {
      return { role: msg.role, content: msg.content.map((c) => ({ type: 'text' as const, text: c.text as string })) }
    }
    throw new Bad(`messages[${i}].content must be text or a list of {type: "text", text} blocks`)
  })
  if (messages[0].role !== 'user') throw new Bad('the first message must be from the user')
  return { model, max_tokens: maxTokens as number, system: b.system as string | undefined, messages }
}

Deno.serve(async (req) => {
  const c = claims(req)
  if (c.role !== 'authenticated' || typeof c.sub !== 'string' || !UUID.test(c.sub)) {
    return reply(401, { error: 'sign in first: this needs the JWT of a user' })
  }
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  const limit = Math.min(1024, Math.max(1, Number(setting('max_request_kb')) || 32)) * 1024
  if (Number(req.headers.get('content-length') ?? 0) > limit) return reply(413, { error: `the body is larger than ${limit >> 10} KB` })
  const raw = await req.text()
  if (new TextEncoder().encode(raw).length > limit) return reply(413, { error: `the body is larger than ${limit >> 10} KB` })
  let inp
  try {
    const b = JSON.parse(raw)
    if (!b || typeof b !== 'object' || Array.isArray(b)) throw new Bad('the body must be a JSON object')
    inp = parse(b)
  } catch (e) {
    return reply(400, { error: e instanceof Bad ? e.message : 'the body is not valid JSON' })
  }
  try {
    const [{ q }] = await sql`select plugin_llm_proxy.reserve(${c.sub}) as q`
    if (!q.ok) {
      await sql`select plugin_llm_proxy.settle(${c.sub}, ${inp.model}, 0, 0, 'quota', '', 0, false)`
      return reply(429, { error: 'the daily quota is used up: try again tomorrow (UTC)', quota: q })
    }
    const t0 = Date.now()
    const r = await call(inp)
    const status = r.ok ? (r.stop_reason === 'refusal' ? 'refused' : 'ok') : 'error'
    await sql`select plugin_llm_proxy.settle(${c.sub}, ${r.model ?? inp.model}, ${r.input_tokens}, ${r.output_tokens}, ${status},
      ${r.error ?? ''}, ${Date.now() - t0}, ${!!r.unanswered})`
    if (!r.ok) return reply(r.status, { error: r.error })
    const used = r.input_tokens + r.output_tokens
    return reply(200, {
      id: r.id, model: r.model, content: r.content, stop_reason: r.stop_reason,
      usage: { input_tokens: r.input_tokens, output_tokens: r.output_tokens },
      quota: { requests_left: q.requests_per_day - q.requests, tokens_left: Math.max(0, q.tokens_per_day - q.tokens - used) },
    })
  } catch (e) {
    console.error('llm-proxy chat: error', (e as Error).message)
    return reply(500, { error: 'the request failed' })
  }
})
