import assert from 'node:assert/strict'
import { test } from 'node:test'
import { PostgrestError, createClient } from '../../src/index.js'
import { KEY, URL_, mockFetch } from './mock.js'

const mk = (handler: Parameters<typeof mockFetch>[0] = () => ({ json: [] }), extra: Record<string, unknown> = {}) => {
  const m = mockFetch(handler)
  return { ...m, c: createClient(URL_, KEY, { fetch: m.fetch, auth: { autoRefreshToken: false }, ...extra }) }
}
const q = (url: string) => new URL(url).searchParams

test('select sends apikey, bearer key, schema profile and the columns', async () => {
  const { c, calls } = mk(() => ({ json: [{ id: 1 }] }))
  const r = await c.from('todos').select('id, title , owner:profiles(name, "full name")')
  assert.deepEqual(r.data, [{ id: 1 }])
  assert.equal(r.error, null)
  assert.equal(r.status, 200)
  const call = calls[0]!
  assert.equal(new URL(call.url).pathname, '/p/abc123/rest/v1/todos')
  assert.equal(q(call.url).get('select'), 'id,title,owner:profiles(name,"full name")')
  assert.equal(call.headers.apikey, KEY)
  assert.equal(call.headers.authorization, `Bearer ${KEY}`)
  assert.equal(call.headers['accept-profile'], 'public')
  assert.equal(call.headers.accept, 'application/json')
})

test('filters build PostgREST operators', async () => {
  const { c, calls } = mk()
  await c.from('t').select().eq('a', 1).neq('b', 'x').gt('c', 2).gte('d', 3).lt('e', 4).lte('f', 5).like('g', 'a%').ilike('h', 'B%').is('i', null).is('j', true)
    .in('k', [1, 'two words', 'a,b', 'q"t']).contains('l', ['x', 'y']).containedBy('m', { a: 1 }).overlaps('n', [1, 2]).rangeGt('o', '[1,2)').textSearch('p', 'cat dog', { config: 'english', type: 'plain' })
    .textSearch('p2', 'x').not('r', 'in', ['a', 'b']).not('s', 'eq', 5).or('a.eq.1,b.eq.2').or('x.eq.1', { foreignTable: 'child' }).match({ m1: 1, m2: 'z' }).filter('w', 'adj', '[1,2)')
  const p = q(calls[0]!.url)
  const want: [string, string][] = [
    ['a', 'eq.1'], ['b', 'neq.x'], ['c', 'gt.2'], ['d', 'gte.3'], ['e', 'lt.4'], ['f', 'lte.5'], ['g', 'like.a%'], ['h', 'ilike.B%'], ['i', 'is.null'], ['j', 'is.true'],
    ['k', 'in.(1,"two words","a,b","q\\"t")'], ['l', 'cs.{x,y}'], ['m', 'cd.{"a":1}'], ['n', 'ov.{1,2}'], ['o', 'sr.[1,2)'], ['p', 'plfts(english).cat dog'], ['p2', 'fts.x'],
    ['r', 'not.in.(a,b)'], ['s', 'not.eq.5'], ['or', '(a.eq.1,b.eq.2)'], ['child.or', '(x.eq.1)'], ['m1', 'eq.1'], ['m2', 'eq.z'], ['w', 'adj.[1,2)'],
  ]
  for (const [k, v] of want) assert.equal(p.get(k), v, k)
})

test('order, limit and range', async () => {
  const { c, calls } = mk()
  await c.from('t').select().order('a').order('b', { ascending: false, nullsFirst: true }).order('c', { foreignTable: 'x', nullsFirst: false }).limit(5).range(10, 19)
  const p = q(calls[0]!.url)
  assert.equal(p.get('order'), 'a.asc,b.desc.nullsfirst')
  assert.equal(p.get('x.order'), 'c.asc.nullslast')
  assert.equal(p.get('offset'), '10')
  assert.equal(p.get('limit'), '10')
  const { c: c2, calls: k2 } = mk()
  await c2.from('t').select('*, child(*)').limit(3, { foreignTable: 'child' })
  assert.equal(q(k2[0]!.url).get('child.limit'), '3')
})

test('count reads Content-Range; head sends HEAD', async () => {
  const { c, calls } = mk(() => ({ json: [], headers: { 'content-range': '0-9/42' } }))
  const r = await c.from('t').select('*', { count: 'exact' })
  assert.equal(r.count, 42)
  assert.equal(calls[0]!.headers.prefer, 'count=exact')
  const h = mk(() => ({ status: 200, headers: { 'content-range': '*/17' } }))
  const r2 = await h.c.from('t').select('*', { count: 'planned', head: true })
  assert.equal(h.calls[0]!.method, 'HEAD')
  assert.equal(r2.count, 17)
  assert.equal(r2.data, null)
})

test('insert: JSON body, no representation by default, select asks for it', async () => {
  const { c, calls } = mk((x) => (x.headers.prefer?.includes('return=representation') ? { status: 201, json: [{ id: 1, v: 'a' }] } : { status: 201 }))
  const a = await c.from('t').insert({ v: 'a' })
  assert.equal(a.error, null)
  assert.equal(a.data, null)
  assert.equal(calls[0]!.method, 'POST')
  assert.deepEqual(calls[0]!.body, { v: 'a' })
  assert.equal(calls[0]!.headers['content-type'], 'application/json')
  assert.equal(calls[0]!.headers['content-profile'], 'public')
  const b = await c.from('t').insert([{ v: 'a' }]).select()
  assert.deepEqual(b.data, [{ id: 1, v: 'a' }])
  assert.equal(calls[1]!.headers.prefer, 'return=representation')
  assert.equal(q(calls[1]!.url).get('select'), '*')
})

test('insert with different keys sends the columns list', async () => {
  const { c, calls } = mk(() => ({ status: 201 }))
  await c.from('t').insert([{ a: 1 }, { a: 2, b: 3 }], { defaultToNull: false })
  assert.equal(q(calls[0]!.url).get('columns'), '"a","b"')
  assert.match(calls[0]!.headers.prefer!, /missing=default/)
})

test('upsert, update and delete', async () => {
  const { c, calls } = mk(() => ({ status: 204 }))
  await c.from('t').upsert({ id: 1 }, { onConflict: 'id' })
  assert.equal(q(calls[0]!.url).get('on_conflict'), 'id')
  assert.equal(calls[0]!.headers.prefer, 'resolution=merge-duplicates')
  await c.from('t').upsert({ id: 1 }, { ignoreDuplicates: true })
  assert.equal(calls[1]!.headers.prefer, 'resolution=ignore-duplicates')
  await c.from('t').update({ v: 2 }).eq('id', 1)
  assert.equal(calls[2]!.method, 'PATCH')
  assert.equal(q(calls[2]!.url).get('id'), 'eq.1')
  await c.from('t').delete({ count: 'exact' }).eq('id', 1)
  assert.equal(calls[3]!.method, 'DELETE')
  assert.equal(calls[3]!.headers.prefer, 'count=exact')
})

test('errors keep the PostgREST fields', async () => {
  const { c } = mk(() => ({ status: 400, json: { code: '42P01', message: 'relation "nope" does not exist', details: null, hint: 'check the name' } }))
  const r = await c.from('nope').select()
  assert.equal(r.data, null)
  assert.ok(r.error instanceof PostgrestError)
  assert.equal(r.error?.code, '42P01')
  assert.equal(r.error?.hint, 'check the name')
  assert.equal(r.status, 400)
})

test('a plain-text error body becomes the message', async () => {
  const { c } = mk(() => ({ status: 502, text: 'Bad gateway' }))
  const r = await c.from('t').select()
  assert.equal(r.error?.message, 'Bad gateway')
})

test('throwOnError throws', async () => {
  const { c } = mk(() => ({ status: 401, json: { code: 'PGRST301', message: 'JWT expired' } }))
  await assert.rejects(async () => { await c.from('t').select().throwOnError() }, (e: PostgrestError) => e.code === 'PGRST301')
})

test('a network error returns an error with status 0', async () => {
  const c = createClient(URL_, KEY, { fetch: async () => { throw new TypeError('fetch failed') } })
  const r = await c.from('t').select()
  assert.match(r.error?.message ?? '', /FetchError: fetch failed/)
  assert.equal(r.status, 0)
})

test('single sends the object Accept header; maybeSingle returns null for no rows', async () => {
  const { c, calls } = mk(() => ({ json: { id: 1 } }))
  const s = await c.from('t').select().eq('id', 1).single()
  assert.deepEqual(s.data, { id: 1 })
  assert.equal(calls[0]!.headers.accept, 'application/vnd.pgrst.object+json')
  const none = mk(() => ({ json: [] }))
  const m = await none.c.from('t').select().maybeSingle()
  assert.equal(m.data, null)
  assert.equal(m.error, null)
  const one = mk(() => ({ json: [{ id: 5 }] }))
  assert.deepEqual((await one.c.from('t').select().maybeSingle()).data, { id: 5 })
  const many = mk(() => ({ json: [{ id: 1 }, { id: 2 }] }))
  const e = await many.c.from('t').select().maybeSingle()
  assert.equal(e.error?.code, 'PGRST116')
  const five = mk(() => ({ status: 406, json: { code: 'PGRST116', message: 'JSON object requested, multiple (or no) rows returned', details: 'The result contains 0 rows' } }))
  const sErr = await five.c.from('t').select().single()
  assert.equal(sErr.error?.code, 'PGRST116')
})

test('csv sends Accept text/csv and returns a string', async () => {
  const { c, calls } = mk(() => ({ text: 'a,b\n1,2\n' }))
  const r = await c.from('t').select().csv()
  assert.equal(r.data, 'a,b\n1,2\n')
  assert.equal(calls[0]!.headers.accept, 'text/csv')
})

test('schema() sets the profile headers', async () => {
  const { c, calls } = mk(() => ({ json: [] }))
  await c.schema('private').from('t').select()
  await c.schema('private').from('t').insert({ a: 1 })
  assert.equal(calls[0]!.headers['accept-profile'], 'private')
  assert.equal(calls[1]!.headers['content-profile'], 'private')
  const d = mk(() => ({ json: [] }), { db: { schema: 'api' } })
  await d.c.from('t').select()
  assert.equal(d.calls[0]!.headers['accept-profile'], 'api')
})

test('rpc: POST body, GET query, HEAD, and filters on the result', async () => {
  const { c, calls } = mk(() => ({ json: 3 }))
  const a = await c.rpc('add', { a: 1, b: 2 })
  assert.equal(a.data, 3)
  assert.equal(calls[0]!.method, 'POST')
  assert.equal(new URL(calls[0]!.url).pathname, '/p/abc123/rest/v1/rpc/add')
  assert.deepEqual(calls[0]!.body, { a: 1, b: 2 })
  await c.rpc('ids', { list: [1, 2], name: 'x' }, { get: true })
  assert.equal(calls[1]!.method, 'GET')
  assert.equal(q(calls[1]!.url).get('list'), '{1,2}')
  assert.equal(q(calls[1]!.url).get('name'), 'x')
  await c.rpc('f', {}, { head: true, count: 'exact' })
  assert.equal(calls[2]!.method, 'HEAD')
  await c.rpc('rows').select('id').eq('id', 1).limit(1)
  assert.equal(q(calls[3]!.url).get('id'), 'eq.1')
})

test('the session token replaces the key in Authorization', async () => {
  const sess = (await import('./mock.js')).sessionBody()
  const m = mockFetch((x) => (x.url.includes('/auth/v1/') ? { json: sess } : { json: [] }))
  const c = createClient(URL_, KEY, { fetch: m.fetch, auth: { autoRefreshToken: false } })
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  await c.from('t').select()
  const call = m.calls.find((x) => x.url.includes('/rest/v1/'))!
  assert.equal(call.headers.authorization, `Bearer ${sess.access_token}`)
  assert.equal(call.headers.apikey, KEY)
})

test('abortSignal and timeoutMs abort the request', async () => {
  const slow = async (_u: string, init: RequestInit = {}) =>
    new Promise<Response>((_res, rej) => init.signal?.addEventListener('abort', () => rej(Object.assign(new Error('aborted'), { name: 'AbortError' }))))
  const ctl = new AbortController()
  const c = createClient(URL_, KEY, { fetch: slow })
  const p = c.from('t').select().abortSignal(ctl.signal)
  setTimeout(() => ctl.abort(), 10)
  assert.match((await p).error?.message ?? '', /AbortError/)
  const t = createClient(URL_, KEY, { fetch: slow, timeoutMs: 20 })
  assert.ok((await t.from('t').select()).error)
})
