export type FetchLike = (input: string, init?: RequestInit) => Promise<Response>

/** Join a base URL and a path without double slashes. */
export function joinUrl(base: string, path: string): string {
  return base.replace(/\/+$/, '') + '/' + path.replace(/^\/+/, '')
}

export function normalizeUrl(url: string): string {
  if (!url) throw new Error('kilerstack: the project URL is required')
  let u: URL
  try {
    u = new URL(url)
  } catch {
    throw new Error(`kilerstack: "${url}" is not a valid URL`)
  }
  if (u.protocol !== 'http:' && u.protocol !== 'https:') throw new Error('kilerstack: the project URL must start with http:// or https://')
  return url.replace(/\/+$/, '')
}

/** Read a body as JSON when it is JSON, else as text. An empty body gives null. */
export async function readBody(res: Response): Promise<unknown> {
  const text = await res.text()
  if (text === '') return null
  try {
    return JSON.parse(text)
  } catch {
    return text
  }
}

/** Combine an optional caller signal with an optional timeout. The returned cleanup clears the timer. */
export function makeSignal(signal?: AbortSignal | null, timeoutMs?: number): { signal: AbortSignal | undefined; cleanup: () => void } {
  if (!timeoutMs && !signal) return { signal: undefined, cleanup: () => {} }
  const ctl = new AbortController()
  let timer: ReturnType<typeof setTimeout> | undefined
  const onAbort = () => ctl.abort(signal?.reason)
  if (signal) {
    if (signal.aborted) ctl.abort(signal.reason)
    else signal.addEventListener('abort', onAbort, { once: true })
  }
  if (timeoutMs) timer = setTimeout(() => ctl.abort(new DOMException('The operation timed out', 'TimeoutError')), timeoutMs)
  return {
    signal: ctl.signal,
    cleanup: () => {
      if (timer) clearTimeout(timer)
      signal?.removeEventListener('abort', onAbort)
    },
  }
}

export function toQuery(params: Record<string, string | number | boolean | undefined | null>): string {
  const u = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== null) u.set(k, String(v))
  const s = u.toString()
  return s ? '?' + s : ''
}

export function base64UrlDecode(s: string): string {
  const b = s.replace(/-/g, '+').replace(/_/g, '/')
  const pad = b + '='.repeat((4 - (b.length % 4)) % 4)
  if (typeof atob === 'function') {
    const bin = atob(pad)
    const bytes = Uint8Array.from(bin, (c) => c.charCodeAt(0))
    return new TextDecoder().decode(bytes)
  }
  return Buffer.from(pad, 'base64').toString('utf8')
}

export function decodeJwt(token: string): Record<string, unknown> | null {
  const parts = token.split('.')
  if (parts.length !== 3) return null
  try {
    return JSON.parse(base64UrlDecode(parts[1] as string)) as Record<string, unknown>
  } catch {
    return null
  }
}

export const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms))
