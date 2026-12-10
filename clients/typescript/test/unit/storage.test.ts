import assert from 'node:assert/strict'
import { test } from 'node:test'
import { StorageError, createClient } from '../../src/index.js'
import { KEY, URL_, mockFetch, type Reply } from './mock.js'

const mk = (handler: Parameters<typeof mockFetch>[0] = () => ({ json: {} })) => {
  const m = mockFetch(handler)
  return { ...m, c: createClient(URL_, KEY, { fetch: m.fetch, auth: { autoRefreshToken: false } }) }
}
const B = `${URL_}/storage/v1`

test('bucket calls: list, get, create, update, empty, delete', async () => {
  const { c, calls } = mk(() => ({ json: { name: 'pics', message: 'ok' } }))
  await c.storage.listBuckets({ limit: 5, search: 'p' })
  assert.equal(calls[0]!.url, `${B}/bucket?limit=5&search=p`)
  await c.storage.getBucket('my bucket')
  assert.equal(calls[1]!.url, `${B}/bucket/my%20bucket`)
  await c.storage.createBucket('pics', { public: true, fileSizeLimit: '5MB', allowedMimeTypes: ['image/png'] })
  assert.deepEqual(calls[2]!.body, { id: 'pics', name: 'pics', public: true, file_size_limit: '5MB', allowed_mime_types: ['image/png'] })
  await c.storage.updateBucket('pics', { public: false })
  assert.equal(calls[3]!.method, 'PUT')
  assert.deepEqual(calls[3]!.body, { public: false })
  await c.storage.emptyBucket('pics')
  assert.equal(calls[4]!.url, `${B}/bucket/pics/empty`)
  await c.storage.deleteBucket('pics')
  assert.equal(calls[5]!.method, 'DELETE')
  assert.equal(calls[0]!.headers.apikey, KEY)
})

test('errors become StorageError with status and name', async () => {
  const { c } = mk(() => ({ status: 404, json: { statusCode: '404', error: 'Bucket not found', message: 'Bucket not found' } }))
  const r = await c.storage.getBucket('nope')
  assert.ok(r.error instanceof StorageError)
  assert.equal(r.error?.status, 404)
  assert.equal(r.error?.code, 'Bucket not found')
  assert.equal(r.error?.message, 'Bucket not found')
})

test('upload a string, Uint8Array and Blob with the right headers', async () => {
  const { c, calls } = mk(() => ({ json: { Key: 'pics/a/b c.txt', Id: 'id1' } }))
  const r = await c.storage.from('pics').upload('/a/b c.txt', 'hello', { upsert: true, cacheControl: 60 })
  assert.deepEqual(r.data, { id: 'id1', path: '/a/b c.txt', fullPath: 'pics/a/b c.txt' })
  assert.equal(calls[0]!.url, `${B}/object/pics/a/b%20c.txt`)
  assert.equal(calls[0]!.method, 'POST')
  assert.equal(calls[0]!.headers['content-type'], 'text/plain;charset=UTF-8')
  assert.equal(calls[0]!.headers['x-upsert'], 'true')
  assert.equal(calls[0]!.headers['cache-control'], 'max-age=60')
  await c.storage.from('pics').upload('x.bin', new Uint8Array([1, 2]))
  assert.equal(calls[1]!.headers['content-type'], 'application/octet-stream')
  assert.equal(calls[1]!.headers['x-upsert'], 'false')
  assert.equal(calls[1]!.headers['cache-control'], 'max-age=3600')
  await c.storage.from('pics').upload('x.png', new Blob([new Uint8Array([1])], { type: 'image/png' }))
  assert.equal(calls[2]!.headers['content-type'], 'image/png')
  await c.storage.from('pics').upload('y.png', new Uint8Array([1]), { contentType: 'image/png', metadata: { a: 'é' } })
  assert.equal(calls[3]!.headers['content-type'], 'image/png')
  assert.deepEqual(JSON.parse(Buffer.from(calls[3]!.headers['x-metadata']!, 'base64').toString('utf8')), { a: 'é' })
})

test('upload FormData adds cacheControl and keeps the multipart type', async () => {
  const { c, calls } = mk(() => ({ json: { Key: 'k', Id: 'i' } }))
  const fd = new FormData()
  fd.append('file', new Blob(['x']), 'f.txt')
  await c.storage.from('pics').upload('f.txt', fd)
  assert.ok(fd.has('cacheControl'))
  assert.equal(calls[0]!.headers['content-type'], undefined)
})

test('update uses PUT', async () => {
  const { c, calls } = mk(() => ({ json: { Key: 'k', Id: 'i' } }))
  await c.storage.from('pics').update('a.txt', 'x')
  assert.equal(calls[0]!.method, 'PUT')
})

test('download: plain and with a transform', async () => {
  const { c, calls } = mk(() => ({ text: 'BYTES', headers: { 'content-type': 'application/octet-stream' } }))
  const a = await c.storage.from('pics').download('a b.png')
  assert.equal(await a.data!.text(), 'BYTES')
  assert.equal(calls[0]!.url, `${B}/object/pics/a%20b.png`)
  await c.storage.from('pics').download('a.png', { transform: { width: 50, height: 40, resize: 'contain', quality: 80, format: 'origin' } })
  assert.equal(calls[1]!.url, `${B}/render/image/authenticated/pics/a.png?width=50&height=40&resize=contain&format=origin&quality=80`)
})

test('list sends the prefix and defaults', async () => {
  const { c, calls } = mk(() => ({ json: [{ name: 'a.txt' }] }))
  const r = await c.storage.from('pics').list('folder', { limit: 10, offset: 5, sortBy: { column: 'created_at', order: 'desc' }, search: 'a' })
  assert.equal(r.data?.[0]?.name, 'a.txt')
  assert.deepEqual(calls[0]!.body, { prefix: 'folder', limit: 10, offset: 5, sortBy: { column: 'created_at', order: 'desc' }, search: 'a' })
  await c.storage.from('pics').list()
  assert.deepEqual(calls[1]!.body, { prefix: '', limit: 100, offset: 0, sortBy: { column: 'name', order: 'asc' } })
})

test('remove, move and copy', async () => {
  const { c, calls } = mk((x) => (x.url.endsWith('/copy') ? { json: { Key: 'pics/b.txt' } } : { json: [] }))
  await c.storage.from('pics').remove(['a.txt', 'b/c.txt'])
  assert.equal(calls[0]!.method, 'DELETE')
  assert.equal(calls[0]!.url, `${B}/object/pics`)
  assert.deepEqual(calls[0]!.body, { prefixes: ['a.txt', 'b/c.txt'] })
  await c.storage.from('pics').move('a.txt', 'z/a.txt', { destinationBucket: 'other' })
  assert.deepEqual(calls[1]!.body, { bucketId: 'pics', sourceKey: 'a.txt', destinationKey: 'z/a.txt', destinationBucket: 'other' })
  const cp = await c.storage.from('pics').copy('a.txt', 'b.txt')
  assert.equal(cp.data?.path, 'pics/b.txt')
})

test('exists: false for a missing object, error for others', async () => {
  const miss = mk(() => ({ status: 404, json: { error: 'not_found', message: 'Object not found' } }))
  assert.equal((await miss.c.storage.from('p').exists('a')).data, false)
  const ok = mk(() => ({ json: { name: 'a' } }))
  assert.equal((await ok.c.storage.from('p').exists('a')).data, true)
  const bad = mk(() => ({ status: 500, json: { message: 'boom' } }))
  assert.equal((await bad.c.storage.from('p').exists('a')).error?.status, 500)
})

test('getPublicUrl builds URLs without a request', () => {
  const { c, calls } = mk()
  const s = c.storage.from('pics')
  assert.equal(s.getPublicUrl('a/b c.png').data.publicUrl, `${B}/object/public/pics/a/b%20c.png`)
  assert.equal(s.getPublicUrl('a.png', { download: true }).data.publicUrl, `${B}/object/public/pics/a.png?download=`)
  assert.equal(s.getPublicUrl('a.png', { download: 'x.png' }).data.publicUrl, `${B}/object/public/pics/a.png?download=x.png`)
  assert.equal(s.getPublicUrl('a.png', { transform: { width: 100 } }).data.publicUrl, `${B}/render/image/public/pics/a.png?width=100`)
  assert.equal(calls.length, 0)
})

test('createSignedUrl and createSignedUrls', async () => {
  const { c, calls } = mk((x) =>
    x.url.endsWith('/object/sign/pics') ? { json: [{ path: 'a', signedURL: '/object/sign/pics/a?token=T1', error: null }, { path: 'b', signedURL: null, error: 'Object not found' }] } : { json: { signedURL: '/render/image/sign/pics/a.png?token=T' } },
  )
  const one = await c.storage.from('pics').createSignedUrl('a.png', 60, { transform: { width: 10 }, download: 'dl.png' })
  assert.equal(one.data?.signedUrl, `${B}/render/image/sign/pics/a.png?token=T&download=dl.png`)
  assert.deepEqual(calls[0]!.body, { expiresIn: 60, transform: { width: 10 } })
  const many = await c.storage.from('pics').createSignedUrls(['a', 'b'], 60)
  assert.deepEqual(many.data, [{ path: 'a', signedUrl: `${B}/object/sign/pics/a?token=T1`, error: null }, { path: 'b', signedUrl: null, error: 'Object not found' }])
  assert.deepEqual(calls[1]!.body, { expiresIn: 60, paths: ['a', 'b'] })
})

test('signed upload: create the URL, then upload with the token and no session', async () => {
  const { c, calls } = mk((x) => (x.method === 'POST' ? { json: { url: '/object/upload/sign/docs/a.txt?token=UT' } } : { json: { Key: 'docs/a.txt' } }))
  const s = await c.storage.from('docs').createSignedUploadUrl('a.txt', { upsert: true })
  assert.equal(s.data?.token, 'UT')
  assert.equal(calls[0]!.headers['x-upsert'], 'true')
  const u = await c.storage.from('docs').uploadToSignedUrl('a.txt', 'UT', 'body', { contentType: 'text/plain' })
  assert.deepEqual(u.data, { path: 'a.txt', fullPath: 'docs/a.txt' })
  assert.equal(calls[1]!.method, 'PUT')
  assert.equal(calls[1]!.url, `${B}/object/upload/sign/docs/a.txt?token=UT`)
  assert.equal(calls[1]!.headers.authorization, `Bearer ${KEY}`)
})

test('resumableUpload: create, patch in chunks, report progress', async () => {
  let offset = 0
  const { c, calls } = mk((x): Reply => {
    if (x.method === 'POST') return { status: 201, headers: { location: 'resumable/up1', 'tus-resumable': '1.0.0' } }
    if (x.method === 'PATCH') {
      offset += (x.body as Blob).size
      return { status: 204, headers: { 'upload-offset': String(offset) } }
    }
    return { status: 500 }
  })
  const data = new Uint8Array(600 * 1024)
  const prog: number[] = []
  const r = await c.storage.from('big').resumableUpload('v/clip.bin', data, { chunkSize: 256 * 1024, upsert: true, contentType: 'video/mp4', onProgress: (n) => prog.push(n) })
  assert.equal(r.error, null)
  assert.equal(r.data?.fullPath, 'big/v/clip.bin')
  const create = calls[0]!
  assert.equal(create.url, `${B}/upload/resumable`)
  assert.equal(create.headers['upload-length'], String(600 * 1024))
  assert.equal(create.headers['tus-resumable'], '1.0.0')
  assert.equal(create.headers['x-upsert'], 'true')
  const meta = Object.fromEntries(create.headers['upload-metadata']!.split(',').map((p) => { const [k, v] = p.split(' '); return [k, Buffer.from(v!, 'base64').toString()] }))
  assert.deepEqual(meta, { bucketName: 'big', objectName: 'v/clip.bin', contentType: 'video/mp4', cacheControl: '3600' })
  const patches = calls.filter((x) => x.method === 'PATCH')
  assert.equal(patches.length, 3)
  assert.equal(patches[0]!.url, `${B}/upload/resumable/up1`)
  assert.equal(patches[0]!.headers['content-type'], 'application/offset+octet-stream')
  assert.deepEqual(patches.map((p) => p.headers['upload-offset']), ['0', String(256 * 1024), String(512 * 1024)])
  assert.deepEqual(prog, [256 * 1024, 512 * 1024, 600 * 1024])
})

test('resumableUpload resumes from the server offset after a failed chunk', async () => {
  let offset = 0
  let failed = false
  const { c, calls } = mk((x): Reply => {
    if (x.method === 'POST') return { status: 201, headers: { location: 'resumable/up2' } }
    if (x.method === 'HEAD') return { status: 200, headers: { 'upload-offset': String(offset) } }
    if (!failed && offset > 0) { failed = true; return { status: 503, text: 'busy' } }
    offset += (x.body as Blob).size
    return { status: 204, headers: { 'upload-offset': String(offset) } }
  })
  const r = await c.storage.from('big').resumableUpload('a.bin', new Uint8Array(600 * 1024), { chunkSize: 256 * 1024 })
  assert.equal(r.error, null)
  assert.ok(calls.some((x) => x.method === 'HEAD'))
  assert.equal(offset, 600 * 1024)
})

test('resumableUpload does not retry a 4xx answer', async () => {
  const { c, calls } = mk((x) => (x.method === 'POST' ? { status: 201, headers: { location: 'resumable/up3' } } : { status: 413, json: { message: 'too big' } }))
  const r = await c.storage.from('big').resumableUpload('a.bin', new Uint8Array(10))
  assert.equal(r.error?.status, 413)
  assert.equal(calls.filter((x) => x.method === 'PATCH').length, 1)
})
