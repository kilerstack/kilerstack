import { FunctionsFetchError, FunctionsHttpError, FunctionsRelayError } from './errors.js'
import { type FetchLike, joinUrl, makeSignal } from './http.js'
import type { Result } from './types.js'

export interface FunctionsInit {
  /** Project URL. Functions live under `<url>/functions/v1`. */
  url: string
  key: string
  fetch: FetchLike
  headers: Record<string, string>
  accessToken: () => Promise<string | undefined>
  timeoutMs?: number
}

export interface InvokeOptions {
  /** Default POST. */
  method?: 'POST' | 'GET' | 'PUT' | 'PATCH' | 'DELETE'
  headers?: Record<string, string>
  /** An object or array is sent as JSON. A string, Blob, ArrayBuffer or FormData is sent as is. */
  body?: unknown
  signal?: AbortSignal
  /** Extra path after the function name, for example `/items/1`. */
  path?: string
}

type FnError = FunctionsHttpError | FunctionsRelayError | FunctionsFetchError

export class FunctionsClient {
  constructor(private readonly o: FunctionsInit) {}

  /**
   * Call an Edge Function. The answer is parsed by its content type:
   * JSON gives an object, `text/*` a string, `application/octet-stream` a Blob, `text/event-stream` the Response body stream.
   * A status outside 200-299 gives a `FunctionsHttpError` with the Response in `error.context`.
   */
  async invoke<T = any>(name: string, opts: InvokeOptions = {}): Promise<Result<T, FnError>> {
    const token = (await this.o.accessToken()) ?? this.o.key
    const headers: Record<string, string> = { ...this.o.headers, apikey: this.o.key, Authorization: `Bearer ${token}`, ...opts.headers }
    let body: BodyInit | undefined
    const b = opts.body
    if (b !== undefined && b !== null) {
      const raw = (typeof Blob !== 'undefined' && b instanceof Blob) || b instanceof ArrayBuffer || ArrayBuffer.isView(b) || (typeof FormData !== 'undefined' && b instanceof FormData) || typeof b === 'string' || (typeof ReadableStream !== 'undefined' && b instanceof ReadableStream)
      if (raw) {
        body = b as BodyInit
        if (typeof b === 'string' && !hasHeader(headers, 'content-type')) headers['Content-Type'] = 'text/plain'
        else if (typeof Blob !== 'undefined' && b instanceof Blob && b.type && !hasHeader(headers, 'content-type')) headers['Content-Type'] = b.type
        else if ((b instanceof ArrayBuffer || ArrayBuffer.isView(b)) && !hasHeader(headers, 'content-type')) headers['Content-Type'] = 'application/octet-stream'
      } else {
        body = JSON.stringify(b)
        if (!hasHeader(headers, 'content-type')) headers['Content-Type'] = 'application/json'
      }
    }
    const { signal, cleanup } = makeSignal(opts.signal, this.o.timeoutMs)
    let res: Response
    try {
      const init: RequestInit & { duplex?: string } = { method: opts.method ?? 'POST', headers, body, signal }
      if (typeof ReadableStream !== 'undefined' && body instanceof ReadableStream) init.duplex = 'half'
      res = await this.o.fetch(joinUrl(this.o.url, `functions/v1/${encodeURIComponent(name)}`) + (opts.path ? '/' + opts.path.replace(/^\/+/, '') : ''), init)
    } catch (e) {
      cleanup()
      return { data: null, error: new FunctionsFetchError(e) }
    }
    cleanup()
    if (res.headers.get('x-relay-error') === 'true') return { data: null, error: new FunctionsRelayError(res) }
    if (!res.ok) return { data: null, error: new FunctionsHttpError(res) }
    const type = (res.headers.get('content-type') ?? 'text/plain').split(';')[0]?.trim().toLowerCase() ?? 'text/plain'
    let data: unknown
    try {
      if (type === 'application/json' || type.endsWith('+json')) data = res.status === 204 ? null : await res.json()
      else if (type === 'application/octet-stream' || type === 'application/pdf') data = await res.blob()
      else if (type === 'text/event-stream') data = res.body
      else if (type === 'multipart/form-data') data = await res.formData()
      else data = await res.text()
    } catch (e) {
      return { data: null, error: new FunctionsFetchError(e) }
    }
    return { data: data as T, error: null }
  }
}

function hasHeader(h: Record<string, string>, name: string): boolean {
  return Object.keys(h).some((k) => k.toLowerCase() === name)
}
