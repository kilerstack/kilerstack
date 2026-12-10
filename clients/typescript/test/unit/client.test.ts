import assert from 'node:assert/strict'
import { test } from 'node:test'
import { VERSION, createClient } from '../../src/index.js'
import { KEY, URL_, mockFetch } from './mock.js'

test('createClient validates the URL and the key', () => {
  assert.throws(() => createClient('', KEY), /project URL is required/)
  assert.throws(() => createClient('not a url', KEY), /not a valid URL/)
  assert.throws(() => createClient('ftp://x.y', KEY), /http:\/\/ or https:\/\//)
  assert.throws(() => createClient(URL_, ''), /key is required/)
})

test('a trailing slash in the URL is removed', async () => {
  const { fetch, calls } = mockFetch(() => ({ json: [] }))
  await createClient(URL_ + '/', KEY, { fetch }).from('t').select()
  assert.equal(new URL(calls[0]!.url).pathname, '/p/abc123/rest/v1/t')
})

test('every service sends X-Client-Info and the custom headers', async () => {
  const { fetch, calls } = mockFetch(() => ({ json: {} }))
  const c = createClient(URL_, KEY, { fetch, headers: { 'x-app': 'demo' }, auth: { autoRefreshToken: false } })
  await c.from('t').select()
  await c.storage.listBuckets()
  await c.functions.invoke('f')
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  assert.equal(calls.length, 4)
  for (const x of calls) {
    assert.equal(x.headers['x-client-info'], `kilerstack-ts/${VERSION}`)
    assert.equal(x.headers['x-app'], 'demo')
  }
})

test('the key never appears in an error message', async () => {
  const { fetch } = mockFetch(() => ({ status: 401, json: { message: 'Invalid API key' } }))
  const c = createClient(URL_, 'super-secret-key-123', { fetch })
  const r = await c.from('t').select()
  assert.ok(!JSON.stringify(r).includes('super-secret-key-123'))
})
