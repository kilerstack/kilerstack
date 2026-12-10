import assert from 'node:assert/strict'
import { createHash, randomBytes } from 'node:crypto'
import { after, before, test } from 'node:test'
import { deflateSync } from 'node:zlib'
import { createClient } from '../../src/index.js'
import { type Project, createProject, deleteProject, haveServer, quiet, sql, uniq } from './env.js'

const skip = haveServer() ? false : 'set KS_ADMIN_PASSWORD (and run a server) to run the integration tests'
let p: Project
let user: ReturnType<typeof createClient>
let uid = ''

/** A solid-colour PNG of w x h pixels. */
function png(w: number, h: number): Uint8Array {
  const crcTable = Array.from({ length: 256 }, (_, n) => { let c = n; for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1; return c >>> 0 })
  const crc = (b: Buffer) => { let c = 0xffffffff; for (const x of b) c = crcTable[(c ^ x) & 0xff]! ^ (c >>> 8); return (c ^ 0xffffffff) >>> 0 }
  const chunk = (t: string, d: Buffer) => { const l = Buffer.alloc(4); l.writeUInt32BE(d.length); const td = Buffer.concat([Buffer.from(t), d]); const c = Buffer.alloc(4); c.writeUInt32BE(crc(td)); return Buffer.concat([l, td, c]) }
  const ihdr = Buffer.alloc(13); ihdr.writeUInt32BE(w, 0); ihdr.writeUInt32BE(h, 4); ihdr[8] = 8; ihdr[9] = 2
  const row = Buffer.concat([Buffer.from([0]), Buffer.alloc(w * 3, 0x80)])
  const raw = Buffer.concat(Array.from({ length: h }, () => row))
  return new Uint8Array(Buffer.concat([Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]), chunk('IHDR', ihdr), chunk('IDAT', deflateSync(raw)), chunk('IEND', Buffer.alloc(0))]))
}
const pngSize = (b: Uint8Array): [number, number] => { const v = new DataView(b.buffer, b.byteOffset); return [v.getUint32(16), v.getUint32(20)] }
const sha = (b: Uint8Array | Buffer) => createHash('sha256').update(b).digest('hex')

before(async () => {
  if (skip) return
  p = await createProject(uniq('ts-stor'))
  await sql(p, `
    create policy docs_all on storage.objects for all to authenticated using (bucket_id = 'docs' and (storage.foldername(name))[1] = auth.uid()::text) with check (bucket_id = 'docs' and (storage.foldername(name))[1] = auth.uid()::text);
  `)
  user = createClient(p.url, p.anonKey, quiet)
  const r = await user.auth.signUp({ email: `${uniq('st')}@example.com`, password: 'Passw0rd!ts-client' })
  uid = r.data!.user!.id
  assert.equal((await p.service.storage.createBucket('docs', { public: false })).error, null)
  assert.equal((await p.service.storage.createBucket('pics', { public: true })).error, null)
})
after(async () => { await deleteProject(p) })

test('buckets: create, list, get, update, empty, delete, and errors', { skip }, async () => {
  const s = p.service.storage
  assert.equal((await s.createBucket('tmp1', { public: false, fileSizeLimit: 1024, allowedMimeTypes: ['text/plain'] })).error, null)
  const got = await s.getBucket('tmp1')
  assert.equal(got.data?.public, false)
  assert.equal(got.data?.file_size_limit, 1024)
  assert.deepEqual(got.data?.allowed_mime_types, ['text/plain'])
  assert.ok((await s.listBuckets()).data!.some((b) => b.id === 'tmp1'))
  assert.equal((await s.updateBucket('tmp1', { public: true })).error, null)
  assert.equal((await s.getBucket('tmp1')).data?.public, true)
  const dup = await s.createBucket('tmp1')
  assert.ok(dup.error)
  assert.ok(dup.error!.status === 409 || dup.error!.status === 400)
  assert.equal((await s.from('tmp1').upload('a.txt', 'x', { contentType: 'text/plain' })).error, null)
  assert.ok((await s.deleteBucket('tmp1')).error, 'a bucket with files cannot be deleted')
  assert.equal((await s.emptyBucket('tmp1')).error, null)
  assert.equal((await s.deleteBucket('tmp1')).error, null)
  assert.ok((await s.getBucket('tmp1')).error)
  assert.ok((await p.anon.storage.createBucket('anon-made')).error, 'anon cannot create a bucket')
})

test('limits: size and mime type are enforced', { skip }, async () => {
  const s = p.service.storage
  await s.createBucket('lim', { fileSizeLimit: 10, allowedMimeTypes: ['text/plain'] })
  assert.ok((await s.from('lim').upload('big.txt', '01234567890123', { contentType: 'text/plain' })).error)
  assert.ok((await s.from('lim').upload('a.png', new Uint8Array([1]), { contentType: 'image/png' })).error)
  assert.equal((await s.from('lim').upload('ok.txt', 'tiny', { contentType: 'text/plain' })).error, null)
})

test('upload, download, list, info, exists, copy, move, remove', { skip }, async () => {
  const b = user.storage.from('docs')
  const data = randomBytes(5000)
  const up = await b.upload(`${uid}/a/data.bin`, data, { contentType: 'application/octet-stream', cacheControl: 120, metadata: { source: 'test' } })
  assert.equal(up.error, null)
  assert.equal(up.data?.path, `${uid}/a/data.bin`)
  const dl = await b.download(`${uid}/a/data.bin`)
  assert.equal(sha(Buffer.from(await dl.data!.arrayBuffer())), sha(data))
  const again = await b.upload(`${uid}/a/data.bin`, data)
  assert.ok(again.error, 'a second upload without upsert is refused')
  assert.equal((await b.upload(`${uid}/a/data.bin`, Buffer.from('new'), { upsert: true })).error, null)
  assert.equal(await (await b.download(`${uid}/a/data.bin`)).data!.text(), 'new')
  assert.equal((await b.update(`${uid}/a/data.bin`, 'newer', { contentType: 'text/plain' })).error, null)
  assert.equal(await (await b.download(`${uid}/a/data.bin`)).data!.text(), 'newer')
  assert.equal((await b.upload(`${uid}/b.txt`, new Blob(['blob body'], { type: 'text/plain' }))).error, null)
  const list = await b.list(uid, { sortBy: { column: 'name', order: 'asc' } })
  assert.deepEqual(list.data!.map((o) => o.name), ['a', 'b.txt'])
  assert.equal((await b.list(`${uid}/a`, { search: 'data' })).data?.length, 1)
  assert.equal((await b.exists(`${uid}/b.txt`)).data, true)
  assert.equal((await b.exists(`${uid}/missing.txt`)).data, false)
  assert.equal((await b.copy(`${uid}/b.txt`, `${uid}/c.txt`)).error, null)
  assert.equal((await b.move(`${uid}/c.txt`, `${uid}/moved/c.txt`)).error, null)
  assert.equal(await (await b.download(`${uid}/moved/c.txt`)).data!.text(), 'blob body')
  assert.equal((await b.remove([`${uid}/moved/c.txt`, `${uid}/b.txt`])).error, null)
  assert.equal((await b.exists(`${uid}/b.txt`)).data, false)
})

test('policies: another user and anon cannot read or write', { skip }, async () => {
  await user.storage.from('docs').upload(`${uid}/secret.txt`, 'mine')
  const other = createClient(p.url, p.anonKey, quiet)
  await other.auth.signUp({ email: `${uniq('ot')}@example.com`, password: 'Passw0rd!ts-client' })
  assert.ok((await other.storage.from('docs').download(`${uid}/secret.txt`)).error)
  assert.ok((await other.storage.from('docs').upload(`${uid}/hack.txt`, 'x')).error)
  assert.ok((await p.anon.storage.from('docs').download(`${uid}/secret.txt`)).error)
  const l = await other.storage.from('docs').list(uid)
  assert.deepEqual(l.data, [])
})

test('public URL works without a key; a private object does not', { skip }, async () => {
  await p.service.storage.from('pics').upload('hello.txt', 'public hello', { contentType: 'text/plain' })
  const url = p.anon.storage.from('pics').getPublicUrl('hello.txt').data.publicUrl
  const r = await fetch(url)
  assert.equal(r.status, 200)
  assert.equal(await r.text(), 'public hello')
  const dl = await fetch(p.anon.storage.from('pics').getPublicUrl('hello.txt', { download: 'x.txt' }).data.publicUrl)
  assert.match(dl.headers.get('content-disposition') ?? '', /attachment/)
  await user.storage.from('docs').upload(`${uid}/priv.txt`, 'private')
  const direct = await fetch(`${p.url}/storage/v1/object/public/docs/${uid}/priv.txt`)
  assert.ok(direct.status >= 400)
})

test('signed URLs: one, many, expiry text and download', { skip }, async () => {
  const b = user.storage.from('docs')
  await b.upload(`${uid}/s1.txt`, 'signed one')
  await b.upload(`${uid}/s2.txt`, 'signed two')
  const one = await b.createSignedUrl(`${uid}/s1.txt`, 60)
  assert.equal(one.error, null)
  const r = await fetch(one.data!.signedUrl)
  assert.equal(r.status, 200)
  assert.equal(await r.text(), 'signed one')
  const dl = await fetch((await b.createSignedUrl(`${uid}/s1.txt`, 60, { download: 'out.txt' })).data!.signedUrl)
  assert.match(dl.headers.get('content-disposition') ?? '', /out\.txt/)
  const many = await b.createSignedUrls([`${uid}/s1.txt`, `${uid}/s2.txt`, `${uid}/missing.txt`], 60)
  assert.equal(many.error, null)
  assert.equal(many.data!.length, 3)
  assert.equal(await (await fetch(many.data![1]!.signedUrl!)).text(), 'signed two')
  assert.ok(many.data![2]!.error, 'a missing object has an error')
  assert.equal((await fetch(one.data!.signedUrl.replace(/token=[^&]+/, 'token=bad'))).status >= 400, true)
})

test('signed upload URL: create as owner, upload with a client that has no session', { skip }, async () => {
  const path = `${uid}/by-token.txt`
  const s = await user.storage.from('docs').createSignedUploadUrl(path)
  assert.equal(s.error, null)
  const bare = createClient(p.url, p.anonKey, quiet)
  const up = await bare.storage.from('docs').uploadToSignedUrl(path, s.data!.token, 'via token', { contentType: 'text/plain' })
  assert.equal(up.error, null)
  assert.equal(await (await user.storage.from('docs').download(path)).data!.text(), 'via token')
  const wrong = await bare.storage.from('docs').uploadToSignedUrl(path, 'not-a-token', 'x')
  assert.ok(wrong.error)
})

test('image transforms: public URL, download, signed URL', { skip }, async () => {
  const img = png(400, 200)
  assert.deepEqual(pngSize(img), [400, 200])
  await p.service.storage.from('pics').upload('photo.png', img, { contentType: 'image/png' })
  const pub = p.anon.storage.from('pics')
  const res = await fetch(pub.getPublicUrl('photo.png', { transform: { width: 100 } }).data.publicUrl)
  assert.equal(res.status, 200)
  assert.deepEqual(pngSize(new Uint8Array(await res.arrayBuffer())), [100, 50])
  const cover = await fetch(pub.getPublicUrl('photo.png', { transform: { width: 60, height: 60, resize: 'cover' } }).data.publicUrl)
  assert.deepEqual(pngSize(new Uint8Array(await cover.arrayBuffer())), [60, 60])
  const dl = await p.service.storage.from('pics').download('photo.png', { transform: { width: 50, quality: 70 } })
  assert.equal(dl.error, null)
  assert.equal(dl.data!.type, 'image/png')
  assert.deepEqual(pngSize(new Uint8Array(await dl.data!.arrayBuffer())), [50, 25])
  const fmt = await p.service.storage.from('pics').download('photo.png', { transform: { width: 50, format: 'webp' as never } })
  assert.equal(fmt.error?.status, 400, 'the server keeps the source format and refuses a conversion')
  const signed = await p.service.storage.from('pics').createSignedUrl('photo.png', 60, { transform: { width: 40, height: 40, resize: 'contain' } })
  assert.equal(signed.error, null)
  assert.match(signed.data!.signedUrl, /\/render\/image\/sign\//)
  const sr = await fetch(signed.data!.signedUrl)
  assert.deepEqual(pngSize(new Uint8Array(await sr.arrayBuffer())), [40, 20])
  const bad = await fetch(pub.getPublicUrl('photo.png', { transform: { width: 99999 } }).data.publicUrl)
  assert.equal(bad.status, 400)
})

test('resumable upload: 3 MB in 1 MB chunks arrives intact', { skip }, async () => {
  await p.service.storage.createBucket('big', { public: false })
  const data = randomBytes(3 * 1024 * 1024 + 77)
  const seen: number[] = []
  const up = await p.service.storage.from('big').resumableUpload('v/clip.bin', data, { chunkSize: 1024 * 1024, contentType: 'application/octet-stream', onProgress: (n) => seen.push(n) })
  assert.equal(up.error, null)
  assert.equal(seen.at(-1), data.length)
  assert.ok(seen.length >= 4)
  const dl = await p.service.storage.from('big').download('v/clip.bin')
  assert.equal(sha(Buffer.from(await dl.data!.arrayBuffer())), sha(data))
  const again = await p.service.storage.from('big').resumableUpload('v/clip.bin', new Uint8Array(10))
  assert.ok(again.error, 'an existing object needs upsert')
  assert.equal((await p.service.storage.from('big').resumableUpload('v/clip.bin', new Uint8Array(10), { upsert: true })).error, null)
})

test('resumable upload as a user is checked against the policy', { skip }, async () => {
  const mine = await user.storage.from('docs').resumableUpload(`${uid}/tus.bin`, new Uint8Array(300 * 1024), { chunkSize: 256 * 1024 })
  assert.equal(mine.error, null)
  const theirs = await user.storage.from('docs').resumableUpload(`someone-else/tus.bin`, new Uint8Array(10))
  assert.ok(theirs.error)
})
