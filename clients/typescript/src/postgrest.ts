import { PostgrestError, isAbortError, messageOf } from './errors.js'
import { type FetchLike, joinUrl, makeSignal } from './http.js'

export interface PostgrestResponse<T> {
  data: T | null
  error: PostgrestError | null
  /** Row count when you asked for one with `count`. */
  count: number | null
  status: number
  statusText: string
}

export interface RestInit {
  /** Project URL. REST lives under `<url>/rest/v1`. */
  url: string
  key: string
  fetch: FetchLike
  headers: Record<string, string>
  schema: string
  accessToken: () => Promise<string | undefined>
  timeoutMs?: number
}

type Count = 'exact' | 'planned' | 'estimated'
type Value = string | number | boolean | null

/** Quote a value for `in.(...)` and `or=(...)` lists when it holds a reserved character. */
function listItem(v: unknown): string {
  const s = String(v)
  return /[,()"\\\s:]/.test(s) || s === '' ? `"${s.replace(/\\/g, '\\\\').replace(/"/g, '\\"')}"` : s
}

/** Remove white space outside quotes. `a, b ,"c d"` becomes `a,b,"c d"`. */
function cleanColumns(columns: string): string {
  let quoted = false
  let out = ''
  for (const ch of columns) {
    if (/\s/.test(ch) && !quoted) continue
    if (ch === '"') quoted = !quoted
    out += ch
  }
  return out
}

function arrayLiteral(v: unknown[]): string {
  return `{${v.map(listItem).join(',')}}`
}

function setOperand(v: unknown): string {
  if (typeof v === 'string') return v
  if (Array.isArray(v)) return arrayLiteral(v)
  return JSON.stringify(v)
}

/**
 * One REST request. Chain filters and modifiers, then `await` it.
 * `R` is the type of `data`.
 */
export class PostgrestBuilder<R = any> implements PromiseLike<PostgrestResponse<R>> {
  private url: URL
  private method: 'GET' | 'HEAD' | 'POST' | 'PATCH' | 'DELETE' = 'GET'
  private body: unknown = undefined
  private extraHeaders: Record<string, string> = {}
  private prefer = new Set<string>()
  private preferCount: Count | null = null
  private signal: AbortSignal | null = null
  private shouldThrow = false
  private mode: 'many' | 'single' | 'maybe' | 'csv' = 'many'
  private mutation = false

  /** @internal */
  constructor(private readonly init: RestInit, path: string, private readonly schemaName: string) {
    this.url = new URL(joinUrl(init.url, 'rest/v1/' + path))
  }

  // ---- verbs ---------------------------------------------------------

  /** Read rows. After insert, update, upsert or delete it asks the server to return the rows. */
  select(columns = '*', o: { head?: boolean; count?: Count } = {}): this {
    if (this.mutation) this.prefer.add('return=representation')
    else if (o.head) this.method = 'HEAD'
    this.url.searchParams.set('select', cleanColumns(columns))
    if (o.count) this.preferCount = o.count
    return this
  }

  insert(values: object | object[], o: { count?: Count; defaultToNull?: boolean } = {}): this {
    this.method = 'POST'
    this.mutation = true
    this.body = values
    if (o.count) this.preferCount = o.count
    if (o.defaultToNull === false) this.prefer.add('missing=default')
    if (Array.isArray(values)) {
      const cols = [...new Set(values.flatMap((v) => Object.keys(v)))]
      if (cols.length > 0 && values.some((v) => Object.keys(v).length !== cols.length)) {
        this.url.searchParams.set('columns', cols.map((c) => `"${c}"`).join(','))
      }
    }
    return this
  }

  upsert(values: object | object[], o: { onConflict?: string; ignoreDuplicates?: boolean; count?: Count; defaultToNull?: boolean } = {}): this {
    this.insert(values, o)
    this.prefer.add(`resolution=${o.ignoreDuplicates ? 'ignore' : 'merge'}-duplicates`)
    if (o.onConflict) this.url.searchParams.set('on_conflict', o.onConflict)
    return this
  }

  update(values: object, o: { count?: Count } = {}): this {
    this.method = 'PATCH'
    this.mutation = true
    this.body = values
    if (o.count) this.preferCount = o.count
    return this
  }

  delete(o: { count?: Count } = {}): this {
    this.method = 'DELETE'
    this.mutation = true
    if (o.count) this.preferCount = o.count
    return this
  }

  /** @internal */
  asRpc(method: 'GET' | 'HEAD' | 'POST', args: Record<string, unknown>, count?: Count): this {
    this.method = method
    if (method === 'POST') this.body = args
    else {
      for (const [k, v] of Object.entries(args)) this.url.searchParams.append(k, Array.isArray(v) ? arrayLiteral(v) : typeof v === 'object' && v !== null ? JSON.stringify(v) : String(v))
    }
    if (count) this.preferCount = count
    return this
  }

  // ---- filters -------------------------------------------------------

  /** Any operator of PostgREST, for example `filter('age', 'gte', 18)`. */
  filter(column: string, operator: string, value: unknown): this {
    this.url.searchParams.append(column, `${operator}.${value}`)
    return this
  }
  eq(column: string, value: Value): this { return this.filter(column, 'eq', value) }
  neq(column: string, value: Value): this { return this.filter(column, 'neq', value) }
  gt(column: string, value: Value): this { return this.filter(column, 'gt', value) }
  gte(column: string, value: Value): this { return this.filter(column, 'gte', value) }
  lt(column: string, value: Value): this { return this.filter(column, 'lt', value) }
  lte(column: string, value: Value): this { return this.filter(column, 'lte', value) }
  like(column: string, pattern: string): this { return this.filter(column, 'like', pattern) }
  ilike(column: string, pattern: string): this { return this.filter(column, 'ilike', pattern) }
  is(column: string, value: null | boolean): this { return this.filter(column, 'is', value) }
  in(column: string, values: readonly unknown[]): this { return this.filter(column, 'in', `(${values.map(listItem).join(',')})`) }
  contains(column: string, value: string | readonly unknown[] | object): this { return this.filter(column, 'cs', setOperand(value)) }
  containedBy(column: string, value: string | readonly unknown[] | object): this { return this.filter(column, 'cd', setOperand(value)) }
  overlaps(column: string, value: string | readonly unknown[]): this { return this.filter(column, 'ov', setOperand(value)) }
  rangeGt(column: string, range: string): this { return this.filter(column, 'sr', range) }
  rangeGte(column: string, range: string): this { return this.filter(column, 'nxl', range) }
  rangeLt(column: string, range: string): this { return this.filter(column, 'sl', range) }
  rangeLte(column: string, range: string): this { return this.filter(column, 'nxr', range) }
  rangeAdjacent(column: string, range: string): this { return this.filter(column, 'adj', range) }

  textSearch(column: string, query: string, o: { config?: string; type?: 'plain' | 'phrase' | 'websearch' } = {}): this {
    const t = o.type === 'plain' ? 'pl' : o.type === 'phrase' ? 'ph' : o.type === 'websearch' ? 'w' : ''
    return this.filter(column, `${t}fts${o.config ? `(${o.config})` : ''}`, query)
  }

  /** `not('status', 'in', ['a','b'])` becomes `status=not.in.(a,b)`. */
  not(column: string, operator: string, value: unknown): this {
    const v = Array.isArray(value) ? `(${value.map(listItem).join(',')})` : value
    this.url.searchParams.append(column, `not.${operator}.${v}`)
    return this
  }

  /** `or('a.eq.1,b.eq.2')`. Use `foreignTable` to filter an embedded table. */
  or(filters: string, o: { foreignTable?: string } = {}): this {
    this.url.searchParams.append(o.foreignTable ? `${o.foreignTable}.or` : 'or', `(${filters})`)
    return this
  }

  /** Several `eq` filters at once: `match({ a: 1, b: 'x' })`. */
  match(query: Record<string, Value>): this {
    for (const [k, v] of Object.entries(query)) this.eq(k, v)
    return this
  }

  // ---- modifiers -----------------------------------------------------

  order(column: string, o: { ascending?: boolean; nullsFirst?: boolean; foreignTable?: string } = {}): this {
    const key = o.foreignTable ? `${o.foreignTable}.order` : 'order'
    const term = `${column}.${o.ascending === false ? 'desc' : 'asc'}${o.nullsFirst === undefined ? '' : o.nullsFirst ? '.nullsfirst' : '.nullslast'}`
    const cur = this.url.searchParams.get(key)
    this.url.searchParams.set(key, cur ? `${cur},${term}` : term)
    return this
  }

  limit(count: number, o: { foreignTable?: string } = {}): this {
    this.url.searchParams.set(o.foreignTable ? `${o.foreignTable}.limit` : 'limit', String(count))
    return this
  }

  /** Rows `from` to `to`, both included, counting from 0. */
  range(from: number, to: number, o: { foreignTable?: string } = {}): this {
    const p = o.foreignTable ? `${o.foreignTable}.` : ''
    this.url.searchParams.set(`${p}offset`, String(from))
    this.url.searchParams.set(`${p}limit`, String(to - from + 1))
    return this
  }

  /** Exactly one row. Zero or many rows give an error with code `PGRST116`. */
  single(): PostgrestBuilder<R extends readonly (infer U)[] ? U : R> {
    this.mode = 'single'
    return this as never
  }
  /** One row or `null`. More than one row gives an error with code `PGRST116`. */
  maybeSingle(): PostgrestBuilder<(R extends readonly (infer U)[] ? U : R) | null> {
    this.mode = 'maybe'
    return this as never
  }
  /** Ask for CSV. `data` is a string. */
  csv(): PostgrestBuilder<string> {
    this.mode = 'csv'
    return this as never
  }
  /** Change the type of `data`. No runtime effect. */
  returns<T>(): PostgrestBuilder<T> {
    return this as never
  }
  abortSignal(signal: AbortSignal): this {
    this.signal = signal
    return this
  }
  /** Throw a `PostgrestError` instead of returning it in `error`. */
  throwOnError(): this {
    this.shouldThrow = true
    return this
  }
  setHeader(name: string, value: string): this {
    this.extraHeaders[name] = value
    return this
  }

  // ---- run -----------------------------------------------------------

  then<A = PostgrestResponse<R>, B = never>(
    onfulfilled?: ((value: PostgrestResponse<R>) => A | PromiseLike<A>) | null,
    onrejected?: ((reason: unknown) => B | PromiseLike<B>) | null,
  ): PromiseLike<A | B> {
    return this.run().then(onfulfilled, onrejected)
  }

  private async run(): Promise<PostgrestResponse<R>> {
    const i = this.init
    const headers: Record<string, string> = { ...i.headers, ...this.extraHeaders, apikey: i.key }
    const token = (await i.accessToken()) ?? i.key
    headers.Authorization = `Bearer ${token}`
    if (this.schemaName) headers[this.method === 'GET' || this.method === 'HEAD' ? 'Accept-Profile' : 'Content-Profile'] = this.schemaName
    if (this.body !== undefined) headers['Content-Type'] = 'application/json'
    if (this.mode === 'single') headers.Accept = 'application/vnd.pgrst.object+json'
    else if (this.mode === 'csv') headers.Accept = 'text/csv'
    else headers.Accept = 'application/json'
    const prefer = [...this.prefer]
    if (this.preferCount) prefer.push(`count=${this.preferCount}`)
    if (prefer.length) headers.Prefer = [headers.Prefer, ...prefer].filter(Boolean).join(',')

    const { signal, cleanup } = makeSignal(this.signal, i.timeoutMs)
    let res: Response
    try {
      res = await i.fetch(this.url.toString(), { method: this.method, headers, body: this.body === undefined ? undefined : JSON.stringify(this.body), signal })
    } catch (e) {
      const err = new PostgrestError({ message: isAbortError(e) || (e as Error)?.name === 'TimeoutError' ? `${(e as Error).name}: ${messageOf(e)}` : `FetchError: ${messageOf(e)}`, details: '', hint: '', code: '' })
      if (this.shouldThrow) throw err
      return { data: null, error: err, count: null, status: 0, statusText: '' }
    } finally {
      cleanup()
    }

    const text = this.method === 'HEAD' ? '' : await res.text()
    let count: number | null = null
    if (this.preferCount) {
      const range = res.headers.get('content-range')?.split('/')[1]
      if (range && range !== '*') count = Number(range)
    }
    const base = { count, status: res.status, statusText: res.statusText }

    if (!res.ok) {
      let j: Record<string, unknown> | null = null
      try {
        j = text ? (JSON.parse(text) as Record<string, unknown>) : null
      } catch {
        /* not JSON */
      }
      const err = new PostgrestError({
        message: typeof j?.message === 'string' ? j.message : text || res.statusText || `Request failed with status ${res.status}`,
        details: (j?.details as string | null | undefined) ?? null,
        hint: (j?.hint as string | null | undefined) ?? null,
        code: typeof j?.code === 'string' ? j.code : '',
      })
      if (this.mode === 'maybe' && err.code === 'PGRST116') return { data: null as never, error: null, ...base }
      if (this.shouldThrow) throw err
      return { data: null, error: err, ...base }
    }

    let data: unknown = null
    if (this.method !== 'HEAD' && text !== '') {
      if (this.mode === 'csv') data = text
      else {
        try {
          data = JSON.parse(text)
        } catch {
          data = text
        }
      }
    }
    if (this.mode === 'maybe' && Array.isArray(data)) {
      if (data.length > 1) {
        const err = new PostgrestError({ message: 'JSON object requested, multiple (or no) rows returned', details: `The result contains ${data.length} rows`, hint: null, code: 'PGRST116' })
        if (this.shouldThrow) throw err
        return { data: null, error: err, ...base }
      }
      data = data[0] ?? null
    }
    return { data: data as R, error: null, ...base }
  }
}

/** Entry point for one table. Pick a verb to get a builder. */
export class PostgrestTable<Row extends Record<string, any> = any> {
  constructor(private readonly init: RestInit, private readonly table: string, private readonly schemaName: string) {}
  private b() {
    return new PostgrestBuilder<Row[]>(this.init, this.table, this.schemaName)
  }
  select(columns = '*', o: { head?: boolean; count?: Count } = {}) { return this.b().select(columns, o) }
  insert(values: Partial<Row> | Partial<Row>[], o: { count?: Count; defaultToNull?: boolean } = {}) { return this.b().insert(values, o) }
  upsert(values: Partial<Row> | Partial<Row>[], o: { onConflict?: string; ignoreDuplicates?: boolean; count?: Count; defaultToNull?: boolean } = {}) { return this.b().upsert(values, o) }
  update(values: Partial<Row>, o: { count?: Count } = {}) { return this.b().update(values, o) }
  delete(o: { count?: Count } = {}) { return this.b().delete(o) }
}

/** `from()` and `rpc()` for one schema. */
export class PostgrestClient {
  constructor(private readonly init: RestInit) {}

  from<Row extends Record<string, any> = any>(table: string): PostgrestTable<Row> {
    return new PostgrestTable<Row>(this.init, table, this.init.schema)
  }

  /** Call a database function. `get: true` sends a GET (for stable functions). `head: true` sends a HEAD. */
  rpc<R = any>(fn: string, args: Record<string, unknown> = {}, o: { get?: boolean; head?: boolean; count?: Count } = {}): PostgrestBuilder<R> {
    return new PostgrestBuilder<R>(this.init, `rpc/${fn}`, this.init.schema).asRpc(o.head ? 'HEAD' : o.get ? 'GET' : 'POST', args, o.count)
  }

  /** Use another schema. The schema must be in the exposed list of the project. */
  schema(name: string): { from: PostgrestClient['from']; rpc: PostgrestClient['rpc'] } {
    const c = new PostgrestClient({ ...this.init, schema: name })
    return { from: c.from.bind(c), rpc: c.rpc.bind(c) }
  }
}
