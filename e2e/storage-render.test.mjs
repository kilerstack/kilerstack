// Image transforms through the real supabase-js: getPublicUrl, createSignedUrl and download with `transform`.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import zlib from 'node:zlib'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject, psqlReload } from './helpers/server.mjs'

const opts = { auth: { persistSession: false, autoRefreshToken: false } }
const stamp = Date.now()
let srv, proj, service, user

// A PNG of w x h pixels (gradient), written by hand: no image library in the tests.
function makePNG(w, h) {
  const crcT = new Int32Array(256).map((_, n) => { let c = n; for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1; return c })
  const crc = (b) => { let c = -1; for (const x of b) c = crcT[(c ^ x) & 255] ^ (c >>> 8); return (c ^ -1) >>> 0 }
  const chunk = (t, d) => { const l = Buffer.alloc(4); l.writeUInt32BE(d.length); const td = Buffer.concat([Buffer.from(t), d]); const c = Buffer.alloc(4); c.writeUInt32BE(crc(td)); return Buffer.concat([l, td, c]) }
  const ihdr = Buffer.alloc(13); ihdr.writeUInt32BE(w, 0); ihdr.writeUInt32BE(h, 4); ihdr[8] = 8; ihdr[9] = 2
  const rows = []
  for (let y = 0; y < h; y++) { const r = Buffer.alloc(1 + w * 3); for (let x = 0; x < w; x++) { r[1 + x * 3] = (x * 255 / w) | 0; r[2 + x * 3] = (y * 255 / h) | 0; r[3 + x * 3] = 128 } rows.push(r) }
  return Buffer.concat([Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]), chunk('IHDR', ihdr), chunk('IDAT', zlib.deflateSync(Buffer.concat(rows))), chunk('IEND', Buffer.alloc(0))])
}
const pngSize = (b) => [b.readUInt32BE(16), b.readUInt32BE(20)]
const fetchBuf = async (url, init) => { const r = await fetch(url, init); return { status: r.status, type: r.headers.get('content-type'), etag: r.headers.get('etag'), cache: r.headers.get('cache-control'), buf: Buffer.from(await r.arrayBuffer()) } }

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-render-${stamp}`)
  service = createClient(proj.url, proj.serviceKey, opts)
  await psqlReload(proj.ref, `
    create policy pics_select on storage.objects for select to authenticated using (bucket_id = 'priv');
  `)
  assert.ifError((await service.storage.createBucket('pics', { public: true })).error)
  assert.ifError((await service.storage.createBucket('priv', { public: false })).error)
  const png = makePNG(400, 200)
  for (const [b, p] of [['pics', 'a/photo.png'], ['priv', 'photo.png']]) {
    assert.ifError((await service.storage.from(b).upload(p, png, { contentType: 'image/png' })).error)
  }
  assert.ifError((await service.storage.from('pics').upload('note.txt', Buffer.from('hello'), { contentType: 'text/plain' })).error)
  const c = createClient(proj.url, proj.anonKey, opts)
  const su = await c.auth.signUp({ email: `render-${stamp}@example.com`, password: 'Passw0rd!render' })
  assert.ifError(su.error)
  user = c
})

after(async () => {
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

test('getPublicUrl with transform resizes, keeps the aspect ratio and the PNG type', async () => {
  const { data } = service.storage.from('pics').getPublicUrl('a/photo.png', { transform: { width: 100 } })
  assert.match(data.publicUrl, /\/render\/image\/public\/pics\/a\/photo\.png\?width=100/)
  const r = await fetchBuf(data.publicUrl)
  assert.equal(r.status, 200)
  assert.equal(r.type, 'image/png')
  assert.deepEqual(pngSize(r.buf), [100, 50])
})

test('resize modes: cover cuts to the box, contain fits inside it, fill stretches', async () => {
  const get = async (t) => pngSize((await fetchBuf(service.storage.from('pics').getPublicUrl('a/photo.png', { transform: t }).data.publicUrl)).buf)
  assert.deepEqual(await get({ width: 100, height: 100 }), [100, 100]) // cover is the default
  assert.deepEqual(await get({ width: 100, height: 100, resize: 'contain' }), [100, 50])
  assert.deepEqual(await get({ width: 100, height: 100, resize: 'fill' }), [100, 100])
  assert.deepEqual(await get({ width: 1000 }), [400, 200]) // never enlarged
})

test('the answer has an ETag, and a repeat request with it gets 304', async () => {
  const url = service.storage.from('pics').getPublicUrl('a/photo.png', { transform: { width: 50 } }).data.publicUrl
  const a = await fetchBuf(url)
  assert.ok(a.etag && a.cache)
  const b = await fetchBuf(url, { headers: { 'if-none-match': a.etag } })
  assert.equal(b.status, 304)
  const other = await fetchBuf(service.storage.from('pics').getPublicUrl('a/photo.png', { transform: { width: 51 } }).data.publicUrl)
  assert.notEqual(other.etag, a.etag, 'another size is another ETag')
})

test('bad options and objects that are not images get a 400', async () => {
  const base = `${proj.url}/storage/v1/render/image/public/pics`
  for (const q of ['width=0', 'width=99999', 'width=abc', 'width=10&resize=zoom', 'width=10&format=gif', 'quality=50']) {
    assert.equal((await fetchBuf(`${base}/a/photo.png?${q}`)).status, 400, q)
  }
  assert.equal((await fetchBuf(`${base}/note.txt?width=10`)).status, 400, 'a text file is not an image')
  assert.equal((await fetchBuf(`${base}/missing.png?width=10`)).status, 404)
})

test('format webp and avif are accepted and answered in the source format', async () => {
  for (const format of ['webp', 'avif', 'origin']) {
    const r = await fetchBuf(service.storage.from('pics').getPublicUrl('a/photo.png', { transform: { width: 40, format } }).data.publicUrl)
    assert.equal(r.status, 200, format)
    assert.equal(r.type, 'image/png', format)
  }
})

test('a private bucket is not served on the public route', async () => {
  const r = await fetchBuf(`${proj.url}/storage/v1/render/image/public/priv/photo.png?width=50`)
  assert.ok([400, 404].includes(r.status), String(r.status))
})

test('download with transform needs the user to be allowed to read the object (RLS)', async () => {
  const ok = await user.storage.from('priv').download('photo.png', { transform: { width: 80 } })
  assert.ifError(ok.error)
  assert.deepEqual(pngSize(Buffer.from(await ok.data.arrayBuffer())), [80, 40])
  const anon = createClient(proj.url, proj.anonKey, opts)
  const no = await anon.storage.from('priv').download('photo.png', { transform: { width: 80 } })
  assert.ok(no.error, 'anon has no select policy')
})

test('signed URL with transform: the options are in the token and cannot be changed', async () => {
  const { data, error } = await service.storage.from('priv').createSignedUrl('photo.png', 60, { transform: { width: 60, height: 60, resize: 'contain' } })
  assert.ifError(error)
  assert.match(data.signedUrl, /\/storage\/v1\/render\/image\/sign\/priv\/photo\.png\?token=/)
  const r = await fetchBuf(data.signedUrl) // no apikey, the token is the credential
  assert.equal(r.status, 200)
  assert.deepEqual(pngSize(r.buf), [60, 30])
  const tampered = await fetchBuf(data.signedUrl + '&width=300')
  assert.deepEqual(pngSize(tampered.buf), [60, 30], 'a width in the query is ignored')
  const wrongObject = data.signedUrl.replace('photo.png', 'other.png')
  assert.equal((await fetchBuf(wrongObject)).status, 401)
  const plain = await service.storage.from('priv').createSignedUrl('photo.png', 60)
  const plainOnRender = plain.data.signedUrl.replace('/object/sign/', '/render/image/sign/')
  assert.equal((await fetchBuf(plainOnRender)).status, 400, 'a token with no transform does not open the render route')
})

test('object routes still work as before', async () => {
  const r = await fetchBuf(service.storage.from('pics').getPublicUrl('a/photo.png').data.publicUrl)
  assert.equal(r.status, 200)
  assert.deepEqual(pngSize(r.buf), [400, 200], 'no transform: the original')
})
