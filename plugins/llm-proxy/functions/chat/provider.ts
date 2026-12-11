// The provider call, kept in one file: another provider is a new call() with the same Input and Result.
// The chat function and the ui function each have a copy (functions are standalone); a test checks they match.
//
// Anthropic Messages API: POST <base_url>/v1/messages with x-api-key and anthropic-version. Non-streaming.
// The key is PLUGIN_LLM_PROXY_API_KEY; it is never logged or returned.

export interface Message { role: 'user' | 'assistant'; content: string | { type: 'text'; text: string }[] }
export interface Input { model: string; system?: string; messages: Message[]; max_tokens: number }
export interface Result {
  ok: boolean
  /** HTTP status to answer the app with. */
  status: number
  id?: string
  model?: string
  content?: { type: string; text?: string }[]
  stop_reason?: string | null
  input_tokens: number
  output_tokens: number
  error?: string
  /** true when the provider never answered (network, timeout): the request is given back. */
  unanswered?: boolean
}

const setting = (key: string) => (Deno.env.get(`PLUGIN_LLM_PROXY_SETTING_${key.toUpperCase()}`) ?? '').trim()
// Models that accept server-side refusal fallbacks ("fallbacks": "default", beta header below).
const FALLBACK_MODELS = new Set(['claude-fable-5-2', 'claude-fable-5-1', 'claude-opus-5-5', 'claude-opus-5', 'claude-sonnet-5-5'])

export async function call(inp: Input, timeoutMs = 60_000): Promise<Result> {
  const key = Deno.env.get('PLUGIN_LLM_PROXY_API_KEY') ?? ''
  if (!key) return { ok: false, status: 503, input_tokens: 0, output_tokens: 0, error: 'the secret API_KEY is not set', unanswered: true }
  const base = (setting('base_url') || 'https://api.anthropic.com').replace(/\/+$/, '')
  const headers: Record<string, string> = { 'content-type': 'application/json', 'x-api-key': key, 'anthropic-version': '2023-06-01' }
  const body: Record<string, unknown> = { model: inp.model, max_tokens: inp.max_tokens, messages: inp.messages }
  if (inp.system) body.system = inp.system
  if (setting('refusal_fallback') !== 'false' && FALLBACK_MODELS.has(inp.model)) {
    headers['anthropic-beta'] = 'server-side-fallback-2026-07-01'
    body.fallbacks = 'default'
  }
  let r: Response
  try {
    r = await fetch(`${base}/v1/messages`, { method: 'POST', headers, body: JSON.stringify(body), signal: AbortSignal.timeout(timeoutMs) })
  } catch (e) {
    const err = e as Error
    const why = err.name === 'TimeoutError' ? `no answer in ${timeoutMs / 1000} s` : `${err.name}: ${err.message}`.slice(0, 200)
    return { ok: false, status: 502, input_tokens: 0, output_tokens: 0, error: `the provider cannot be reached (${why})`, unanswered: true }
  }
  const j = await r.json().catch(() => ({})) as Record<string, any>
  const usage = (j.usage ?? {}) as Record<string, unknown>
  const tokens = { input_tokens: Number(usage.input_tokens) || 0, output_tokens: Number(usage.output_tokens) || 0 }
  if (!r.ok) {
    const msg = typeof j.error?.message === 'string' ? j.error.message.slice(0, 200) : ''
    // 429 and 529 from the provider are its own limits; anything else is a bad gateway for the app.
    const status = r.status === 400 ? 400 : r.status === 429 || r.status === 529 ? 503 : 502
    return { ok: false, status, ...tokens, error: `the provider answered ${r.status}${msg ? ': ' + msg : ''}`, unanswered: r.status >= 500 }
  }
  const content = Array.isArray(j.content) ? j.content.map((b: Record<string, unknown>) =>
    b.type === 'text' ? { type: 'text', text: String(b.text ?? '') } : { type: String(b.type) }) : []
  return { ok: true, status: 200, id: j.id, model: j.model, content, stop_reason: j.stop_reason ?? null, ...tokens }
}
