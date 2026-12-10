export interface Call {
  url: string
  method: string
  headers: Record<string, string>
  /** Parsed JSON body, or the raw body when it is not JSON. */
  body: any
  signal?: AbortSignal | null
}

export type Reply = Response | { status?: number; json?: unknown; text?: string; headers?: Record<string, string> }

export function reply(r: Reply): Response {
  if (r instanceof Response) return r
  const headers = new Headers(r.headers)
  if (r.json !== undefined) {
    headers.set('content-type', 'application/json')
    return new Response(JSON.stringify(r.json), { status: r.status ?? 200, headers })
  }
  const status = r.status ?? 200
  return new Response(status === 204 || status === 304 ? null : (r.text ?? ''), { status, headers })
}

/** A fetch that records every call and answers with `handler`. */
export function mockFetch(handler: (c: Call, n: number) => Reply | Promise<Reply>) {
  const calls: Call[] = []
  const fetch = async (url: string, init: RequestInit = {}): Promise<Response> => {
    const headers: Record<string, string> = {}
    for (const [k, v] of Object.entries((init.headers ?? {}) as Record<string, string>)) headers[k.toLowerCase()] = v
    let body: any = init.body
    if (typeof body === 'string') {
      try {
        body = JSON.parse(body)
      } catch {
        /* keep the string */
      }
    }
    const c: Call = { url, method: init.method ?? 'GET', headers, body, signal: init.signal }
    calls.push(c)
    return reply(await handler(c, calls.length))
  }
  return { fetch, calls }
}

export const URL_ = 'http://kilerstack.test/p/abc123'
export const KEY = 'anon-key-xyz'

export function jwt(claims: Record<string, unknown>): string {
  const b = (o: unknown) => Buffer.from(JSON.stringify(o)).toString('base64url')
  return `${b({ alg: 'HS256', typ: 'JWT' })}.${b(claims)}.sig`
}

export function sessionBody(over: Record<string, unknown> = {}) {
  const exp = Math.floor(Date.now() / 1000) + 3600
  return {
    access_token: jwt({ sub: 'u1', role: 'authenticated', exp }),
    refresh_token: 'refresh-1',
    token_type: 'bearer',
    expires_in: 3600,
    expires_at: exp,
    user: { id: 'u1', aud: 'authenticated', email: 'a@b.c', app_metadata: {}, user_metadata: {}, created_at: '2026-01-01T00:00:00Z' },
    ...over,
  }
}

export const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms))
