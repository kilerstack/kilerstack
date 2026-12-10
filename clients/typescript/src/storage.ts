import { StorageError, isAbortError, messageOf } from './errors.js'
import { type FetchLike, joinUrl, makeSignal, readBody, sleep } from './http.js'
import type { StorageResult } from './types.js'

export interface StorageInit {
  /** Project URL. Storage lives under `<url>/storage/v1`. */
  url: string
  key: string
  fetch: FetchLike
  headers: Record<string, string>
  accessToken: () => Promise<string | undefined>
  timeoutMs?: number
}

export interface Bucket {
  id: string
  name: string
  public: boolean
  owner?: string
  file_size_limit?: number | null
  allowed_mime_types?: string[] | null
  created_at: string
  updated_at: string
}

export interface FileObject {
  name: string
  id: string | null
  bucket_id?: string
  owner?: string
  updated_at: string | null
  created_at: string | null
  last_accessed_at: string | null
  metadata: Record<string, unknown> | null
}

export interface BucketOptions {
  public?: boolean
  /** Bytes (number) or a string such as `"5MB"`. */
  fileSizeLimit?: number | string | null
  allowedMimeTypes?: string[] | null
}

export interface TransformOptions {
  width?: number
  height?: number
  resize?: 'cover' | 'contain' | 'fill'
  /** 20 to 100. */
  quality?: number
  /** kilerstack keeps the source format. `origin` is the only value the server accepts. */
  format?: 'origin'
}

export interface UploadOptions {
  /** Seconds, or a full Cache-Control value. Default 3600. */
  cacheControl?: string | number
  contentType?: string
  /** Replace an existing object. Default false. */
  upsert?: boolean
  /** Custom metadata stored with the object. */
  metadata?: Record<string, unknown>
  signal?: AbortSignal
}

export type UploadBody = string | Blob | ArrayBuffer | ArrayBufferView | ReadableStream | FormData | URLSearchParams

/** One path with a segment per `/`, each encoded. */
function encPath(p: string): string {
  return p.replace(/^\/+|\/+$/g, '').split('/').map(encodeURIComponent).join('/')
}

function transformQuery(t?: TransformOptions): URLSearchParams {
  const q = new URLSearchParams()
  if (!t) return q
  for (const k of ['width', 'height', 'resize', 'format', 'quality'] as const) if (t[k] !== undefined) q.set(k, String(t[k]))
  return q
}

export class StorageClient {
  /** @internal */
  readonly base: string
  constructor(readonly init: StorageInit) {
    this.base = joinUrl(init.url, 'storage/v1')
  }

  /** @internal */
  async authHeaders(extra: Record<string, string> = {}): Promise<Record<string, string>> {
    const token = (await this.init.accessToken()) ?? this.init.key
    return { ...this.init.headers, apikey: this.init.key, Authorization: `Bearer ${token}`, ...extra }
  }

  /** @internal Send a request. Returns the Response for a 2xx answer, else throws StorageError. */
  async send(method: string, path: string, o: { headers?: Record<string, string>; body?: BodyInit | null; json?: unknown; signal?: AbortSignal | null; skipAuth?: boolean; duplex?: boolean } = {}): Promise<Response> {
    const headers = o.skipAuth ? { ...this.init.headers, apikey: this.init.key, Authorization: `Bearer ${this.init.key}`, ...o.headers } : await this.authHeaders(o.headers)
    let body: BodyInit | null | undefined = o.body
    if (o.json !== undefined) {
      headers['Content-Type'] = 'application/json'
      body = JSON.stringify(o.json)
    }
    const { signal, cleanup } = makeSignal(o.signal, this.init.timeoutMs)
    try {
      const init: RequestInit & { duplex?: string } = { method, headers, body, signal }
      if (o.duplex) init.duplex = 'half'
      const res = await this.init.fetch(path.startsWith('http') ? path : this.base + path, init)
      if (!res.ok) throw await toStorageError(res)
      return res
    } catch (e) {
      if (e instanceof StorageError) throw e
      throw new StorageError(isAbortError(e) ? 'The request was aborted' : `Failed to reach the storage service: ${messageOf(e)}`, 0, 'unexpected_failure')
    } finally {
      cleanup()
    }
  }

  /** @internal */
  async json<T>(method: string, path: string, o: Parameters<StorageClient['send']>[2] = {}): Promise<StorageResult<T>> {
    try {
      const res = await this.send(method, path, o)
      return { data: (await readBody(res)) as T, error: null }
    } catch (e) {
      return { data: null, error: e as StorageError }
    }
  }

  // ---- buckets -------------------------------------------------------

  listBuckets(o: { limit?: number; offset?: number; search?: string; sortColumn?: string; sortOrder?: 'asc' | 'desc' } = {}): Promise<StorageResult<Bucket[]>> {
    const q = new URLSearchParams()
    for (const [k, v] of Object.entries(o)) if (v !== undefined) q.set(k, String(v))
    return this.json('GET', '/bucket' + (q.size ? `?${q}` : ''))
  }
  getBucket(id: string): Promise<StorageResult<Bucket>> {
    return this.json('GET', `/bucket/${encodeURIComponent(id)}`)
  }
  createBucket(id: string, o: BucketOptions = {}): Promise<StorageResult<{ name: string }>> {
    return this.json('POST', '/bucket', { json: { id, name: id, public: o.public ?? false, file_size_limit: o.fileSizeLimit ?? null, allowed_mime_types: o.allowedMimeTypes ?? null } })
  }
  updateBucket(id: string, o: BucketOptions): Promise<StorageResult<{ message: string }>> {
    const body: Record<string, unknown> = {}
    if (o.public !== undefined) body.public = o.public
    if (o.fileSizeLimit !== undefined) body.file_size_limit = o.fileSizeLimit
    if (o.allowedMimeTypes !== undefined) body.allowed_mime_types = o.allowedMimeTypes
    return this.json('PUT', `/bucket/${encodeURIComponent(id)}`, { json: body })
  }
  emptyBucket(id: string): Promise<StorageResult<{ message: string }>> {
    return this.json('POST', `/bucket/${encodeURIComponent(id)}/empty`, { json: {} })
  }
  deleteBucket(id: string): Promise<StorageResult<{ message: string }>> {
    return this.json('DELETE', `/bucket/${encodeURIComponent(id)}`, { json: {} })
  }

  /** Work with the objects of one bucket. */
  from(bucket: string): StorageBucket {
    return new StorageBucket(this, bucket)
  }
}

export class StorageBucket {
  constructor(private readonly s: StorageClient, readonly bucket: string) {}

  private p(path: string): string {
    return `${encodeURIComponent(this.bucket)}/${encPath(path)}`
  }

  private async prepare(body: UploadBody, o: UploadOptions): Promise<{ body: BodyInit; headers: Record<string, string>; duplex: boolean }> {
    const headers: Record<string, string> = {}
    const cc = o.cacheControl ?? 3600
    if (typeof FormData !== 'undefined' && body instanceof FormData) {
      if (!body.has('cacheControl')) body.append('cacheControl', String(cc))
      if (o.metadata && !body.has('metadata')) body.append('metadata', JSON.stringify(o.metadata))
      return { body, headers, duplex: false }
    }
    headers['Cache-Control'] = /^\d+$/.test(String(cc)) ? `max-age=${cc}` : String(cc)
    if (o.metadata) headers['x-metadata'] = btoa(unescape(encodeURIComponent(JSON.stringify(o.metadata))))
    const blobType = typeof Blob !== 'undefined' && body instanceof Blob ? body.type : ''
    headers['Content-Type'] = o.contentType ?? (blobType || (typeof body === 'string' ? 'text/plain;charset=UTF-8' : 'application/octet-stream'))
    const isStream = typeof ReadableStream !== 'undefined' && body instanceof ReadableStream
    return { body: body as BodyInit, headers, duplex: isStream }
  }

  private async put(method: 'POST' | 'PUT', url: string, body: UploadBody, o: UploadOptions, extra: Record<string, string> = {}, skipAuth = false) {
    const p = await this.prepare(body, o)
    return this.s.send(method, url, { body: p.body, headers: { ...p.headers, ...extra }, duplex: p.duplex, signal: o.signal, skipAuth })
  }

  async upload(path: string, body: UploadBody, o: UploadOptions = {}): Promise<StorageResult<{ id: string; path: string; fullPath: string }>> {
    try {
      const res = await this.put('POST', `/object/${this.p(path)}`, body, o, { 'x-upsert': String(o.upsert ?? false) })
      const j = (await readBody(res)) as { Id: string; Key: string }
      return { data: { id: j.Id, path, fullPath: j.Key }, error: null }
    } catch (e) {
      return { data: null, error: e as StorageError }
    }
  }

  /** Replace an existing object. */
  async update(path: string, body: UploadBody, o: UploadOptions = {}): Promise<StorageResult<{ id: string; path: string; fullPath: string }>> {
    try {
      const res = await this.put('PUT', `/object/${this.p(path)}`, body, o)
      const j = (await readBody(res)) as { Id: string; Key: string }
      return { data: { id: j.Id, path, fullPath: j.Key }, error: null }
    } catch (e) {
      return { data: null, error: e as StorageError }
    }
  }

  /** Download an object. With `transform` the server resizes images. */
  async download(path: string, o: { transform?: TransformOptions; signal?: AbortSignal } = {}): Promise<StorageResult<Blob>> {
    try {
      const q = transformQuery(o.transform)
      const route = o.transform ? 'render/image/authenticated' : 'object'
      const res = await this.s.send('GET', `/${route}/${this.p(path)}${q.size ? `?${q}` : ''}`, { signal: o.signal })
      return { data: await res.blob(), error: null }
    } catch (e) {
      return { data: null, error: e as StorageError }
    }
  }

  async list(prefix = '', o: { limit?: number; offset?: number; sortBy?: { column: string; order: 'asc' | 'desc' }; search?: string } = {}): Promise<StorageResult<FileObject[]>> {
    return this.s.json('POST', `/object/list/${encodeURIComponent(this.bucket)}`, {
      json: { prefix, limit: o.limit ?? 100, offset: o.offset ?? 0, sortBy: o.sortBy ?? { column: 'name', order: 'asc' }, search: o.search },
    })
  }

  async remove(paths: string[]): Promise<StorageResult<FileObject[]>> {
    return this.s.json('DELETE', `/object/${encodeURIComponent(this.bucket)}`, { json: { prefixes: paths } })
  }

  async move(from: string, to: string, o: { destinationBucket?: string } = {}): Promise<StorageResult<{ message: string }>> {
    return this.s.json('POST', '/object/move', { json: { bucketId: this.bucket, sourceKey: from, destinationKey: to, destinationBucket: o.destinationBucket } })
  }

  async copy(from: string, to: string, o: { destinationBucket?: string } = {}): Promise<StorageResult<{ path: string }>> {
    const r = await this.s.json<{ Key: string }>('POST', '/object/copy', { json: { bucketId: this.bucket, sourceKey: from, destinationKey: to, destinationBucket: o.destinationBucket } })
    return r.error ? r : { data: { path: r.data.Key }, error: null }
  }

  /** Metadata of one object. */
  info(path: string): Promise<StorageResult<Record<string, unknown>>> {
    return this.s.json('GET', `/object/info/${this.p(path)}`)
  }
  /** True when the object exists. A missing object is `false`, not an error. */
  async exists(path: string): Promise<StorageResult<boolean>> {
    const r = await this.info(path)
    if (!r.error) return { data: true, error: null }
    if (r.error.status === 404 || r.error.status === 400) return { data: false, error: null }
    return { data: null, error: r.error }
  }

  /** URL of an object in a public bucket. No request is sent. */
  getPublicUrl(path: string, o: { download?: string | boolean; transform?: TransformOptions } = {}): { data: { publicUrl: string } } {
    const q = transformQuery(o.transform)
    if (o.download !== undefined && o.download !== false) q.set('download', o.download === true ? '' : o.download)
    const route = o.transform ? 'render/image/public' : 'object/public'
    return { data: { publicUrl: `${this.s.base}/${route}/${this.p(path)}${q.size ? `?${q}` : ''}` } }
  }

  async createSignedUrl(path: string, expiresIn: number, o: { download?: string | boolean; transform?: TransformOptions } = {}): Promise<StorageResult<{ signedUrl: string }>> {
    const r = await this.s.json<{ signedURL: string }>('POST', `/object/sign/${this.p(path)}`, { json: { expiresIn, transform: o.transform } })
    if (r.error) return r
    return { data: { signedUrl: this.absolute(r.data.signedURL, o.download) }, error: null }
  }

  async createSignedUrls(paths: string[], expiresIn: number, o: { download?: string | boolean } = {}): Promise<StorageResult<{ path: string | null; signedUrl: string | null; error: string | null }[]>> {
    const r = await this.s.json<{ path: string | null; signedURL: string | null; error: string | null }[]>('POST', `/object/sign/${encodeURIComponent(this.bucket)}`, { json: { expiresIn, paths } })
    if (r.error) return r
    return { data: r.data.map((i) => ({ path: i.path, error: i.error, signedUrl: i.signedURL ? this.absolute(i.signedURL, o.download) : null })), error: null }
  }

  /** A URL and token that let one client upload one object without a session. */
  async createSignedUploadUrl(path: string, o: { upsert?: boolean } = {}): Promise<StorageResult<{ signedUrl: string; token: string; path: string }>> {
    const r = await this.s.json<{ url: string }>('POST', `/object/upload/sign/${this.p(path)}`, { headers: o.upsert ? { 'x-upsert': 'true' } : {} })
    if (r.error) return r
    const signedUrl = this.absolute(r.data.url)
    const token = new URL(signedUrl).searchParams.get('token')
    if (!token) return { data: null, error: new StorageError('The server answered without an upload token', 0, 'no_token') }
    return { data: { signedUrl, token, path }, error: null }
  }

  async uploadToSignedUrl(path: string, token: string, body: UploadBody, o: UploadOptions = {}): Promise<StorageResult<{ path: string; fullPath: string }>> {
    try {
      const res = await this.put('PUT', `/object/upload/sign/${this.p(path)}?token=${encodeURIComponent(token)}`, body, o, {}, true)
      const j = (await readBody(res)) as { Key: string }
      return { data: { path, fullPath: j.Key }, error: null }
    } catch (e) {
      return { data: null, error: e as StorageError }
    }
  }

  /**
   * Upload with the TUS 1.0.0 protocol, in chunks. A failed chunk is retried from the offset the server reports.
   * Use it for large files and bad networks.
   */
  async resumableUpload(path: string, data: Blob | ArrayBuffer | ArrayBufferView, o: UploadOptions & { chunkSize?: number; onProgress?: (sent: number, total: number) => void; retries?: number } = {}): Promise<StorageResult<{ path: string; fullPath: string }>> {
    try {
      const blob = data instanceof Blob ? data : new Blob([data as BlobPart])
      const total = blob.size
      const chunk = Math.max(256 * 1024, o.chunkSize ?? 6 * 1024 * 1024)
      const retries = o.retries ?? 3
      const meta: Record<string, string> = { bucketName: this.bucket, objectName: path.replace(/^\/+/, ''), contentType: o.contentType ?? (blob.type || 'application/octet-stream'), cacheControl: String(o.cacheControl ?? 3600) }
      const metaHeader = Object.entries(meta).map(([k, v]) => `${k} ${b64(v)}`).join(',')
      const tus = { 'Tus-Resumable': '1.0.0' }
      const endpoint = `${this.s.base}/upload/resumable`

      const created = await this.s.send('POST', endpoint, { signal: o.signal, headers: { ...tus, 'Upload-Length': String(total), 'Upload-Metadata': metaHeader, 'x-upsert': String(o.upsert ?? false) } })
      const loc = created.headers.get('location')
      if (!loc) throw new StorageError('The server did not send a Location header', 0, 'tus_no_location')
      const target = new URL(loc, endpoint).toString()

      let offset = 0
      let failures = 0
      while (offset < total || total === 0) {
        try {
          const part = blob.slice(offset, Math.min(total, offset + chunk))
          const res = await this.s.send('PATCH', target, { signal: o.signal, headers: { ...tus, 'Content-Type': 'application/offset+octet-stream', 'Upload-Offset': String(offset), 'x-upsert': String(o.upsert ?? false) }, body: part })
          offset = Number(res.headers.get('upload-offset') ?? offset + part.size)
          failures = 0
          o.onProgress?.(offset, total)
          if (total === 0) break
        } catch (e) {
          const status = e instanceof StorageError ? e.status ?? 0 : 0
          // A 4xx answer is final. A network error or a 5xx answer is retried from the server's offset.
          if (status >= 400 && status < 500) throw e
          if (++failures > retries || o.signal?.aborted) throw e
          await sleep(250 * failures)
          const head = await this.s.send('HEAD', target, { signal: o.signal, headers: tus })
          offset = Number(head.headers.get('upload-offset') ?? offset)
        }
      }
      return { data: { path, fullPath: `${this.bucket}/${path.replace(/^\/+/, '')}` }, error: null }
    } catch (e) {
      return { data: null, error: e instanceof StorageError ? e : new StorageError(messageOf(e), 0, 'unexpected_failure') }
    }
  }

  private absolute(rel: string, download?: string | boolean): string {
    let u = rel.startsWith('http') ? rel : this.s.base + (rel.startsWith('/') ? rel : '/' + rel)
    if (download !== undefined && download !== false) u += `${u.includes('?') ? '&' : '?'}download=${download === true ? '' : encodeURIComponent(download)}`
    return u
  }
}

function b64(s: string): string {
  const bytes = new TextEncoder().encode(s)
  let bin = ''
  for (const b of bytes) bin += String.fromCharCode(b)
  return btoa(bin)
}

async function toStorageError(res: Response): Promise<StorageError> {
  const body = await readBody(res)
  const b = (body && typeof body === 'object' ? body : {}) as Record<string, unknown>
  const msg = typeof b.message === 'string' ? b.message : typeof body === 'string' && body ? body : res.statusText || `Storage request failed with status ${res.status}`
  const code = typeof b.error === 'string' ? b.error : typeof b.code === 'string' ? b.code : undefined
  return new StorageError(msg, res.status, code)
}
