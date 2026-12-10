import assert from 'node:assert/strict'
import { test } from 'node:test'
import { FunctionsFetchError, FunctionsHttpError, FunctionsRelayError, createClient } from '../../src/index.js'
import { KEY, URL_, mockFetch } from './mock.js'

const mk = (handler: Parameters<typeof mockFetch>[0]) => {
  const m = mockFetch(handler)
  return { ...m, c: createClient(URL_, KEY, { fetch: m.fetch, auth: { autoRefreshToken: false } }) }
}

test('invoke posts JSON and parses a JSON answer', async () => {
  const { c, calls } = mk(() => ({ json: { ok: true } }))
  const r = await c.functions.invoke('hello', { body: { name: 'A' } })
  assert.deepEqual(r.data, { ok: true })
  assert.equal(calls[0]!.url, `${URL_}/functions/v1/hello`)
  assert.equal(calls[0]!.method, 'POST')
  assert.equal(calls[0]!.headers['content-type'], 'application/json')
  assert.equal(calls[0]!.headers.authorization, `Bearer ${KEY}`)
  assert.equal(calls[0]!.headers.apikey, KEY)
  assert.deepEqual(calls[0]!.body, { name: 'A' })
})

test('invoke: text, binary, string body, method, headers and path', async () => {
  const text = mk(() => ({ text: 'plain', headers: { 'content-type': 'text/plain' } }))
  assert.equal((await text.c.functions.invoke('t', { method: 'GET', headers: { 'x-a': '1' }, path: '/items/1' })).data, 'plain')
  assert.equal(text.calls[0]!.url, `${URL_}/functions/v1/t/items/1`)
  assert.equal(text.calls[0]!.headers['x-a'], '1')
  assert.equal(text.calls[0]!.body, undefined)
  const bin = mk(() => ({ text: 'BIN', headers: { 'content-type': 'application/octet-stream' } }))
  const blob = (await bin.c.functions.invoke('b', { body: new Uint8Array([1, 2]) })).data as Blob
  assert.equal(await blob.text(), 'BIN')
  assert.equal(bin.calls[0]!.headers['content-type'], 'application/octet-stream')
  const str = mk(() => ({ json: null, status: 200 }))
  await str.c.functions.invoke('s', { body: 'raw text' })
  assert.equal(str.calls[0]!.headers['content-type'], 'text/plain')
  assert.equal(str.calls[0]!.body, 'raw text')
})

test('a non-2xx answer is a FunctionsHttpError with the Response', async () => {
  const { c } = mk(() => ({ status: 400, json: { error: 'bad input' } }))
  const r = await c.functions.invoke('f')
  assert.ok(r.error instanceof FunctionsHttpError)
  assert.equal(r.error?.status, 400)
  assert.deepEqual(await (r.error as FunctionsHttpError).context.json(), { error: 'bad input' })
})

test('x-relay-error is a FunctionsRelayError', async () => {
  const { c } = mk(() => ({ status: 503, json: { message: 'worker down' }, headers: { 'x-relay-error': 'true' } }))
  const r = await c.functions.invoke('f')
  assert.ok(r.error instanceof FunctionsRelayError)
})

test('a network failure is a FunctionsFetchError', async () => {
  const c = createClient(URL_, KEY, { fetch: async () => { throw new TypeError('fetch failed') } })
  const r = await c.functions.invoke('f')
  assert.ok(r.error instanceof FunctionsFetchError)
  assert.match(String((r.error as FunctionsFetchError).context), /fetch failed/)
})

test('invoke sends the session token', async () => {
  const { sessionBody } = await import('./mock.js')
  const s = sessionBody()
  const m = mockFetch((x) => (x.url.includes('/auth/') ? { json: s } : { json: {} }))
  const c = createClient(URL_, KEY, { fetch: m.fetch, auth: { autoRefreshToken: false } })
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  await c.functions.invoke('f')
  assert.equal(m.calls.at(-1)!.headers.authorization, `Bearer ${s.access_token}`)
})
