// Storage acceptance test: real supabase-js storage client against a real kilerstack server.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import fs from 'node:fs'
import http from 'node:http'
import path from 'node:path'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject, psqlReload } from './helpers/server.mjs'
import { HOST, PORT, BASE_DOMAIN, DATA_DIR } from './helpers/env.mjs'

const opts = { auth: { persistSession: false, autoRefreshToken: false } }
const password = 'Passw0rd!e2e-st1'
const stamp = Date.now()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const sha = (buf) => crypto.createHash('sha256').update(buf).digest('hex')

let srv, proj, anon, service, userA, userB, clientA, clientB

/** Raw HTTP request, so the test controls the path and Host header exactly. */
function raw(method, rawPath, { headers = {}, body } = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request({ host: HOST, port: PORT, method, path: rawPath, headers }, (res) => {
      const chunks = []
      res.on('data', (c) => chunks.push(c))
      res.on('end', () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks) }))
    })
    req.on('error', reject)
    if (body) req.write(body)
    req.end()
  })
}

function filesOnDisk(ref, bucket) {
  const dir = path.join(DATA_DIR, 'storage', ref, bucket)
  try { return fs.readdirSync(dir) } catch { return [] }
}

async function signedInClient(email) {
  const c = createClient(proj.url, proj.anonKey, opts)
  const { data, error } = await c.auth.signUp({ email, password })
  assert.ifError(error)
  assert.ok(data.session, 'signUp returns a session (auto confirm)')
  return { client: c, id: data.user.id, token: data.session.access_token }
}

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-storage-${stamp}`)
  anon = createClient(proj.url, proj.anonKey, opts)
  service = createClient(proj.url, proj.serviceKey, opts)
  // Policies: signed-in users may create buckets and own the folder named like their user id in "docs".
  await psqlReload(proj.ref, `
    create policy buckets_insert on storage.buckets for insert to authenticated with check (true);
    create policy buckets_select on storage.buckets for select to authenticated using (true);
    create policy docs_select on storage.objects for select to authenticated
      using (bucket_id = 'docs' and (storage.foldername(name))[1] = auth.uid()::text);
    create policy docs_insert on storage.objects for insert to authenticated
      with check (bucket_id = 'docs' and (storage.foldername(name))[1] = auth.uid()::text);
    create policy docs_update on storage.objects for update to authenticated
      using (bucket_id = 'docs' and (storage.foldername(name))[1] = auth.uid()::text)
      with check (bucket_id = 'docs' and (storage.foldername(name))[1] = auth.uid()::text);
    create policy docs_delete on storage.objects for delete to authenticated
      using (bucket_id = 'docs' and (storage.foldername(name))[1] = auth.uid()::text);
  `)
  const a = await signedInClient(`a-${stamp}@example.com`)
  const b = await signedInClient(`b-${stamp}@example.com`)
  clientA = a.client; userA = a
  clientB = b.client; userB = b
})

after(async () => {
  if (srv && proj) {
    await deleteProject(srv, proj.ref)
    // Deleting a project removes its files.
    assert.equal(fs.existsSync(path.join(DATA_DIR, 'storage', proj.ref)), false, 'storage dir removed with the project')
  }
  if (srv) await srv.stop()
})

// ---------------------------------------------------------------- buckets

test('buckets: anon cannot create a bucket (RLS on storage.buckets)', async () => {
  const { error } = await anon.storage.createBucket('nope')
  assert.ok(error)
  assert.match(error.message, /row-level security/)
})

test('buckets: service role creates, lists, reads and updates buckets', async () => {
  let r = await service.storage.createBucket('pub', { public: true })
  assert.ifError(r.error)
  assert.equal(r.data.name, 'pub')
  r = await service.storage.createBucket('docs', { public: false })
  assert.ifError(r.error)
  r = await service.storage.createBucket('limited', { public: true, fileSizeLimit: '1MB', allowedMimeTypes: ['text/plain', 'image/*'] })
  assert.ifError(r.error)

  const dup = await service.storage.createBucket('pub')
  assert.ok(dup.error, 'duplicate bucket fails')
  assert.equal(dup.error.statusCode, '409')

  const list = await service.storage.listBuckets()
  assert.ifError(list.error)
  const ids = list.data.map((b) => b.id).sort()
  assert.deepEqual(ids, ['docs', 'limited', 'pub'])

  const one = await service.storage.getBucket('limited')
  assert.ifError(one.error)
  assert.equal(one.data.public, true)
  assert.equal(Number(one.data.file_size_limit), 1024 * 1024)
  assert.deepEqual(one.data.allowed_mime_types, ['text/plain', 'image/*'])

  const up = await service.storage.updateBucket('pub', { public: true, fileSizeLimit: 5 * 1024 * 1024 })
  assert.ifError(up.error)
  assert.equal(Number((await service.storage.getBucket('pub')).data.file_size_limit), 5 * 1024 * 1024)

  const missing = await service.storage.getBucket('does-not-exist')
  assert.ok(missing.error)
})

test('buckets: a signed-in user may create a bucket when a policy allows it', async () => {
  const { data, error } = await clientA.storage.createBucket('mine')
  assert.ifError(error)
  assert.equal(data.name, 'mine')
  const list = await clientA.storage.listBuckets()
  assert.ok(list.data.some((b) => b.id === 'mine'))
  // anon sees no buckets (no select policy for anon)
  const anonList = await anon.storage.listBuckets()
  assert.deepEqual(anonList.data, [])
  assert.ifError((await service.storage.deleteBucket('mine')).error)
})

// ---------------------------------------------------------------- upload, download, public

test('upload: Buffer, Blob and string bodies; download returns the same bytes', async () => {
  const bucket = service.storage.from('pub')
  let r = await bucket.upload('hello.txt', Buffer.from('hello storage'), { contentType: 'text/plain' })
  assert.ifError(r.error)
  assert.equal(r.data.path, 'hello.txt')
  assert.equal(r.data.fullPath, 'pub/hello.txt')
  assert.ok(r.data.id)

  r = await bucket.upload('blob/data.json', new Blob([JSON.stringify({ a: 1 })], { type: 'application/json' }))
  assert.ifError(r.error)

  r = await bucket.upload('folder one/with space ü.txt', 'plain string body')
  assert.ifError(r.error)

  const dl = await bucket.download('hello.txt')
  assert.ifError(dl.error)
  assert.equal(await dl.data.text(), 'hello storage')
  const dl2 = await bucket.download('blob/data.json')
  assert.deepEqual(JSON.parse(await dl2.data.text()), { a: 1 })
  assert.equal(dl2.data.type, 'application/json')
  const dl3 = await bucket.download('folder one/with space ü.txt')
  assert.ifError(dl3.error)
  assert.equal(await dl3.data.text(), 'plain string body')
})

test('upload: a second upload to the same path conflicts; upsert and update replace it', async () => {
  const bucket = service.storage.from('pub')
  const dup = await bucket.upload('hello.txt', Buffer.from('other'), { contentType: 'text/plain' })
  assert.ok(dup.error)
  assert.equal(dup.error.statusCode, '409')
  assert.match(dup.error.message, /already exists/i)

  const ups = await bucket.upload('hello.txt', Buffer.from('upserted'), { contentType: 'text/plain', upsert: true })
  assert.ifError(ups.error)
  assert.equal(await (await bucket.download('hello.txt')).data.text(), 'upserted')

  const upd = await bucket.update('hello.txt', Buffer.from('updated!'), { contentType: 'text/plain' })
  assert.ifError(upd.error)
  assert.equal(await (await bucket.download('hello.txt')).data.text(), 'updated!')
  // old versions leave no file behind: hello.txt, blob/data.json, folder one/... = 3 files
  assert.equal(filesOnDisk(proj.ref, 'pub').length, 3)
})

test('public bucket: getPublicUrl works with no apikey; private bucket does not', async () => {
  const { data } = service.storage.from('pub').getPublicUrl('hello.txt')
  const r = await fetch(data.publicUrl)
  assert.equal(r.status, 200)
  assert.equal(await r.text(), 'updated!')
  assert.match(r.headers.get('content-type'), /^text\/plain/)
  assert.ok(r.headers.get('etag'))
  assert.match(r.headers.get('cache-control'), /max-age=3600/)
  assert.equal(r.headers.get('access-control-allow-origin'), '*')

  const dlName = service.storage.from('pub').getPublicUrl('hello.txt', { download: 'renamed.txt' })
  const r2 = await fetch(dlName.data.publicUrl)
  assert.match(r2.headers.get('content-disposition'), /attachment; filename=renamed\.txt/)

  await service.storage.from('docs').upload('public-probe.txt', Buffer.from('secret'), { contentType: 'text/plain' })
  const priv = await fetch(service.storage.from('docs').getPublicUrl('public-probe.txt').data.publicUrl)
  assert.equal(priv.status, 404)
  const missing = await fetch(service.storage.from('pub').getPublicUrl('nope.txt').data.publicUrl)
  assert.equal(missing.status, 404)
  await service.storage.from('docs').remove(['public-probe.txt'])
})

test('public bucket: host mode serves the same object', async () => {
  const r = await raw('GET', '/storage/v1/object/public/pub/hello.txt', { headers: { host: `${proj.ref}.${BASE_DOMAIN}` } })
  assert.equal(r.status, 200)
  assert.equal(r.body.toString(), 'updated!')
})

test('download: Range, HEAD and conditional requests', async () => {
  const url = `${proj.url}/storage/v1/object/public/pub/hello.txt`
  const range = await fetch(url, { headers: { range: 'bytes=0-3' } })
  assert.equal(range.status, 206)
  assert.equal(await range.text(), 'upda')
  const head = await fetch(url, { method: 'HEAD' })
  assert.equal(head.status, 200)
  assert.equal(head.headers.get('content-length'), '8')
  const cond = await fetch(url, { headers: { 'if-none-match': head.headers.get('etag') } })
  assert.equal(cond.status, 304)
})

test('exists and info', async () => {
  const bucket = service.storage.from('pub')
  assert.equal((await bucket.exists('hello.txt')).data, true)
  assert.equal((await bucket.exists('missing.txt')).data, false)
  const info = await bucket.info('hello.txt')
  assert.ifError(info.error)
  assert.equal(info.data.name, 'hello.txt')
  assert.equal(info.data.size, 8)
})

test('upload: a 25 MB file round-trips byte for byte (Blob and raw stream)', async () => {
  const big = crypto.randomBytes(25 * 1024 * 1024)
  const bucket = service.storage.from('docs')
  let r = await bucket.upload('big/blob.bin', new Blob([big], { type: 'application/octet-stream' }))
  assert.ifError(r.error)
  const dl = await bucket.download('big/blob.bin')
  assert.ifError(dl.error)
  assert.equal(sha(Buffer.from(await dl.data.arrayBuffer())), sha(big))

  // Raw streaming body (chunked), no multipart.
  const stream = new ReadableStream({
    start(c) { for (let i = 0; i < big.length; i += 1 << 20) c.enqueue(big.subarray(i, i + (1 << 20))); c.close() },
  })
  const res = await fetch(`${proj.url}/storage/v1/object/docs/big/stream.bin`, {
    method: 'POST', body: stream, duplex: 'half',
    headers: { apikey: proj.serviceKey, authorization: `Bearer ${proj.serviceKey}`, 'content-type': 'application/octet-stream' },
  })
  assert.equal(res.status, 200, await res.clone().text())
  const back = await bucket.download('big/stream.bin')
  assert.ifError(back.error)
  assert.equal(sha(Buffer.from(await back.data.arrayBuffer())), sha(big))
  await bucket.remove(['big/blob.bin', 'big/stream.bin'])
})

// ---------------------------------------------------------------- limits

test('bucket limits: size limit and allowed mime types are enforced', async () => {
  const bucket = service.storage.from('limited')
  const ok = await bucket.upload('ok.txt', Buffer.from('small'), { contentType: 'text/plain' })
  assert.ifError(ok.error)

  const big = await bucket.upload('big.txt', Buffer.alloc(2 * 1024 * 1024, 'a'), { contentType: 'text/plain' })
  assert.ok(big.error)
  assert.equal(big.error.statusCode, '413')

  const badMime = await bucket.upload('x.json', Buffer.from('{}'), { contentType: 'application/json' })
  assert.ok(badMime.error)
  assert.equal(badMime.error.statusCode, '415')

  const img = await bucket.upload('pic.png', Buffer.from([0x89, 0x50, 0x4e, 0x47]), { contentType: 'image/png' })
  assert.ifError(img.error, 'image/* wildcard matches')
  assert.deepEqual(filesOnDisk(proj.ref, 'limited').length, 2, 'rejected uploads leave no file')
})

// ---------------------------------------------------------------- list

test('list: files, folders, sort, search, limit and offset', async () => {
  const bucket = service.storage.from('pub')
  const root = await bucket.list()
  assert.ifError(root.error)
  const names = root.data.map((e) => e.name)
  assert.ok(names.includes('hello.txt'))
  const folder = root.data.find((e) => e.name === 'blob')
  assert.ok(folder, 'folder entry')
  assert.equal(folder.id, null)
  const file = root.data.find((e) => e.name === 'hello.txt')
  assert.ok(file.id)
  assert.equal(file.metadata.size, 8)
  assert.equal(file.metadata.mimetype, 'text/plain')

  const sub = await bucket.list('blob')
  assert.deepEqual(sub.data.map((e) => e.name), ['data.json'])

  const searched = await bucket.list('', { search: 'hel' })
  assert.deepEqual(searched.data.map((e) => e.name), ['hello.txt'])

  const desc = await bucket.list('', { sortBy: { column: 'name', order: 'desc' } })
  const files = desc.data.filter((e) => e.id).map((e) => e.name)
  assert.deepEqual(files, [...files].sort().reverse())

  const paged = await bucket.list('', { limit: 1, offset: 1 })
  assert.equal(paged.data.length, 1)
})

// ---------------------------------------------------------------- RLS

test('RLS: a user writes and reads only in their own folder', async () => {
  const docsA = clientA.storage.from('docs')
  const docsB = clientB.storage.from('docs')

  const own = await docsA.upload(`${userA.id}/a.txt`, Buffer.from('from A'), { contentType: 'text/plain' })
  assert.ifError(own.error)

  const foreign = await docsB.upload(`${userA.id}/evil.txt`, Buffer.from('from B'), { contentType: 'text/plain' })
  assert.ok(foreign.error, 'B cannot write in the folder of A')
  assert.equal(foreign.error.statusCode, '403')
  assert.match(foreign.error.message, /row-level security/)

  const anonUp = await anon.storage.from('docs').upload(`${userA.id}/anon.txt`, Buffer.from('x'))
  assert.ok(anonUp.error, 'anon cannot write')

  const readA = await docsA.download(`${userA.id}/a.txt`)
  assert.ifError(readA.error)
  assert.equal(await readA.data.text(), 'from A')

  const readB = await docsB.download(`${userA.id}/a.txt`)
  assert.ok(readB.error, 'B cannot read the file of A')
  const readAnon = await anon.storage.from('docs').download(`${userA.id}/a.txt`)
  assert.ok(readAnon.error, 'anon cannot read it')

  const listB = await docsB.list(userA.id)
  assert.deepEqual(listB.data, [], 'B sees nothing in the folder of A')
  const listA = await docsA.list(userA.id)
  assert.deepEqual(listA.data.map((e) => e.name), ['a.txt'])

  // Upsert needs UPDATE rights: A may replace, B may not.
  const upsA = await docsA.upload(`${userA.id}/a.txt`, Buffer.from('A v2'), { contentType: 'text/plain', upsert: true })
  assert.ifError(upsA.error)
  const upsB = await docsB.upload(`${userA.id}/a.txt`, Buffer.from('B hijack'), { contentType: 'text/plain', upsert: true })
  assert.ok(upsB.error)
  assert.equal(await (await docsA.download(`${userA.id}/a.txt`)).data.text(), 'A v2')

  // The owner is stored.
  const rows = await service.storage.from('docs').list(userA.id)
  assert.equal(rows.data.length, 1)
})

test('RLS: B cannot move, copy, sign or remove the file of A', async () => {
  const docsB = clientB.storage.from('docs')
  const src = `${userA.id}/a.txt`

  const mv = await docsB.move(src, `${userB.id}/stolen.txt`)
  assert.ok(mv.error, 'move denied')
  const cp = await docsB.copy(src, `${userB.id}/copied.txt`)
  assert.ok(cp.error, 'copy denied')
  const sg = await docsB.createSignedUrl(src, 60)
  assert.ok(sg.error, 'sign denied')
  const sgs = await docsB.createSignedUrls([src], 60)
  assert.ok(sgs.data[0].error, 'sign many reports an error for it')

  const rm = await docsB.remove([src])
  assert.deepEqual(rm.data, [], 'remove deletes nothing')
  assert.equal(await (await clientA.storage.from('docs').download(src)).data.text(), 'A v2')

  // B may not move its own file into A's folder either (WITH CHECK).
  await docsB.upload(`${userB.id}/b.txt`, Buffer.from('B'), { contentType: 'text/plain' })
  const into = await docsB.move(`${userB.id}/b.txt`, `${userA.id}/b.txt`)
  assert.ok(into.error)
  assert.ifError((await docsB.remove([`${userB.id}/b.txt`])).error)
})

test('RLS: a user JWT with a made-up role or a bad signature is refused', async () => {
  const bad = await fetch(`${proj.url}/storage/v1/bucket`, {
    headers: { apikey: proj.anonKey, authorization: `Bearer ${userA.token}x` },
  })
  assert.equal(bad.status, 401)
  const noKey = await fetch(`${proj.url}/storage/v1/bucket`)
  assert.equal(noKey.status, 401)
})

// ---------------------------------------------------------------- signed URLs

test('signed URLs: download with no apikey, bad token, wrong path, expiry', async () => {
  const docsA = clientA.storage.from('docs')
  const p = `${userA.id}/a.txt`
  const { data, error } = await docsA.createSignedUrl(p, 60)
  assert.ifError(error)
  assert.match(data.signedUrl, /\/storage\/v1\/object\/sign\/docs\//)
  const ok = await fetch(data.signedUrl)
  assert.equal(ok.status, 200)
  assert.equal(await ok.text(), 'A v2')

  const dl = await docsA.createSignedUrl(p, 60, { download: 'out.txt' })
  const r = await fetch(dl.data.signedUrl)
  assert.match(r.headers.get('content-disposition'), /attachment; filename=out\.txt/)

  const url = new URL(data.signedUrl)
  const tampered = new URL(url); tampered.searchParams.set('token', url.searchParams.get('token').slice(0, -3) + 'abc')
  assert.equal((await fetch(tampered)).status, 401)
  assert.equal((await fetch(`${proj.url}/storage/v1/object/sign/docs/${p}`)).status, 401, 'no token, no apikey')

  // The token is bound to its object.
  await clientA.storage.from('docs').upload(`${userA.id}/other.txt`, Buffer.from('other'), { contentType: 'text/plain' })
  const wrong = new URL(url); wrong.pathname = wrong.pathname.replace('a.txt', 'other.txt')
  assert.equal((await fetch(wrong)).status, 401)

  // A signed token is not an API key.
  const asKey = await fetch(`${proj.url}/storage/v1/bucket`, { headers: { apikey: url.searchParams.get('token') } })
  assert.equal(asKey.status, 401)

  // Expiry.
  const short = await docsA.createSignedUrl(p, 1)
  assert.equal((await fetch(short.data.signedUrl)).status, 200)
  await sleep(2500)
  assert.equal((await fetch(short.data.signedUrl)).status, 401)
  await docsA.remove([`${userA.id}/other.txt`])
})

test('signed URLs: createSignedUrls and a download token cannot upload', async () => {
  const docsA = clientA.storage.from('docs')
  const p = `${userA.id}/a.txt`
  const { data, error } = await docsA.createSignedUrls([p, `${userA.id}/missing.txt`], 60)
  assert.ifError(error)
  assert.ok(data[0].signedUrl)
  assert.equal(data[0].path, p)
  assert.equal(data[1].signedUrl, null)
  assert.ok(data[1].error)

  const token = new URL(data[0].signedUrl).searchParams.get('token')
  const up = await fetch(`${proj.url}/storage/v1/object/upload/sign/docs/${p}?token=${token}`, {
    method: 'PUT', headers: { 'content-type': 'text/plain' }, body: 'x',
  })
  assert.equal(up.status, 401)
})

test('signed upload URL: createSignedUploadUrl then uploadToSignedUrl', async () => {
  const docsA = clientA.storage.from('docs')
  const p = `${userA.id}/signed-upload.txt`
  const { data, error } = await docsA.createSignedUploadUrl(p)
  assert.ifError(error)
  assert.ok(data.token)
  assert.equal(data.path, p)

  // A user without rights cannot get a signed upload URL.
  const denied = await clientB.storage.from('docs').createSignedUploadUrl(p)
  assert.ok(denied.error)

  // The upload itself needs no credentials: use a bare client.
  const bare = createClient(proj.url, proj.anonKey, opts)
  const up = await bare.storage.from('docs').uploadToSignedUrl(p, data.token, Buffer.from('via token'), { contentType: 'text/plain' })
  assert.ifError(up.error)
  assert.equal(await (await docsA.download(p)).data.text(), 'via token')

  // Same token, existing object, no upsert: conflict.
  const again = await bare.storage.from('docs').uploadToSignedUrl(p, data.token, Buffer.from('again'), { contentType: 'text/plain' })
  assert.ok(again.error)
  // Token for another path does not work.
  const other = await bare.storage.from('docs').uploadToSignedUrl(`${userA.id}/other-path.txt`, data.token, Buffer.from('x'))
  assert.ok(other.error)
  await docsA.remove([p])
})

// ---------------------------------------------------------------- move, copy, remove

test('move and copy: inside a bucket and across buckets', async () => {
  const pub = service.storage.from('pub')
  assert.ifError((await pub.upload('mv/source.txt', Buffer.from('payload'), { contentType: 'text/plain' })).error)

  assert.ifError((await pub.move('mv/source.txt', 'mv/moved.txt')).error)
  assert.equal((await pub.exists('mv/source.txt')).data, false)
  assert.equal(await (await pub.download('mv/moved.txt')).data.text(), 'payload')

  const cp = await pub.copy('mv/moved.txt', 'mv/copied.txt')
  assert.ifError(cp.error)
  assert.equal(cp.data.path, 'pub/mv/copied.txt')
  assert.equal(await (await pub.download('mv/copied.txt')).data.text(), 'payload')

  const dupCopy = await pub.copy('mv/moved.txt', 'mv/copied.txt')
  assert.ok(dupCopy.error, 'copy onto an existing object conflicts')

  const cross = await pub.move('mv/moved.txt', 'cross/moved.txt', { destinationBucket: 'docs' })
  assert.ifError(cross.error)
  const docs = service.storage.from('docs')
  assert.equal(await (await docs.download('cross/moved.txt')).data.text(), 'payload')
  assert.equal((await pub.exists('mv/moved.txt')).data, false)

  const missing = await pub.move('mv/absent.txt', 'mv/x.txt')
  assert.ok(missing.error)

  // Removing the copy must not touch the other object that shares its content.
  assert.ifError((await pub.remove(['mv/copied.txt'])).error)
  assert.equal(await (await docs.download('cross/moved.txt')).data.text(), 'payload')
  assert.ifError((await docs.remove(['cross/moved.txt'])).error)
})

test('remove: returns the deleted objects and deletes the files', async () => {
  const pub = service.storage.from('pub')
  await pub.upload('rm/1.txt', Buffer.from('1'))
  await pub.upload('rm/2.txt', Buffer.from('2'))
  const before = filesOnDisk(proj.ref, 'pub').length
  const { data, error } = await pub.remove(['rm/1.txt', 'rm/2.txt', 'rm/none.txt'])
  assert.ifError(error)
  assert.deepEqual(data.map((o) => o.name).sort(), ['rm/1.txt', 'rm/2.txt'])
  assert.equal(filesOnDisk(proj.ref, 'pub').length, before - 2)
  assert.equal((await pub.exists('rm/1.txt')).data, false)
})

// ---------------------------------------------------------------- safety

test('safety: path traversal and bad names never reach the file system', async () => {
  const auth = { apikey: proj.serviceKey, authorization: `Bearer ${proj.serviceKey}` }
  const bodyHeaders = { ...auth, 'content-type': 'text/plain', 'content-length': '4' }
  for (const bad of ['%2e%2e/%2e%2e/evil.txt', '..%2Fevil.txt', 'a/../b.txt', './x.txt', 'a//b.txt', 'a%00b.txt']) {
    const r = await raw('POST', `/p/${proj.ref}/storage/v1/object/pub/${bad}`, { headers: bodyHeaders, body: 'evil' })
    // Dot segments are cleaned by the HTTP server (redirect); the rest is refused by the storage API.
    assert.ok([307, 400].includes(r.status), `upload ${bad}: ${r.status} ${r.body}`)
    if (r.status === 307) assert.ok(!/\.\./.test(r.headers.location ?? ''), 'redirect target is clean')
  }
  for (const bad of ['..%2F..%2Fetc%2Fpasswd', '%2e%2e/%2e%2e/etc/passwd']) {
    const r = await raw('GET', `/p/${proj.ref}/storage/v1/object/public/pub/${bad}`)
    assert.ok([400, 404].includes(r.status), `public ${bad}: ${r.status}`)
    assert.ok(!r.body.toString().includes('root:'))
  }
  // Bucket names are directory names: no separators or dots-only names.
  for (const id of ['..', '.', 'a/b', '.tmp', '../x']) {
    const r = await service.storage.createBucket(id)
    assert.ok(r.error, `bucket ${id} refused`)
  }
  const evil = path.join(DATA_DIR, 'storage', 'evil.txt')
  assert.equal(fs.existsSync(evil), false)
  assert.equal(fs.existsSync(path.join(DATA_DIR, 'evil.txt')), false)
})

test('safety: HTML uploads are served with a sandbox policy', async () => {
  await service.storage.from('pub').upload('page.html', Buffer.from('<script>alert(1)</script>'), { contentType: 'text/html' })
  const r = await fetch(`${proj.url}/storage/v1/object/public/pub/page.html`)
  assert.match(r.headers.get('content-security-policy'), /sandbox/)
  assert.equal(r.headers.get('x-content-type-options'), 'nosniff')
})

test('unsupported features answer 501', async () => {
  const r = await fetch(`${proj.url}/storage/v1/render/image/public/pub/x.png`, { headers: { apikey: proj.anonKey } })
  assert.equal(r.status, 501)
  const t = await fetch(`${proj.url}/storage/v1/upload/resumable`, { method: 'POST', headers: { apikey: proj.anonKey } })
  assert.equal(t.status, 501)
})

// ---------------------------------------------------------------- bucket lifecycle

test('empty and delete a bucket', async () => {
  const bucket = service.storage.from('limited')
  const notEmpty = await service.storage.deleteBucket('limited')
  assert.ok(notEmpty.error, 'delete refuses a bucket with objects')
  assert.ifError((await service.storage.emptyBucket('limited')).error)
  assert.equal(filesOnDisk(proj.ref, 'limited').length, 0)
  assert.deepEqual((await bucket.list()).data, [])
  assert.ifError((await service.storage.deleteBucket('limited')).error)
  assert.ok((await service.storage.getBucket('limited')).error)
})

// ---------------------------------------------------------------- admin API

test('admin API: buckets and objects for the panel', async () => {
  const base = `/projects/${proj.ref}/storage/buckets`
  let r = await srv.admin.request('GET', base)
  assert.equal(r.status, 200)
  const pub = r.json.buckets.find((b) => b.id === 'pub')
  assert.ok(pub)
  assert.ok(pub.objects >= 2)
  assert.ok(pub.bytes > 0)

  r = await srv.admin.request('POST', base, { id: 'panel', public: false, file_size_limit: '2MB' })
  assert.equal(r.status, 201, r.text)
  r = await srv.admin.request('POST', base, { id: 'panel' })
  assert.equal(r.status, 409)
  r = await srv.admin.request('PUT', `${base}/panel`, { public: true })
  assert.equal(r.status, 204)

  // Upload with a raw body (the panel sends the file as the body). Use a bearer token for the raw fetches.
  const tok = await srv.admin.request('POST', '/tokens', { name: `st-${stamp}` })
  assert.equal(tok.status, 201, tok.text)
  const bearer = { authorization: `Bearer ${tok.json.token}` }
  const api = `${srv.origin}/api/admin${base}/panel`
  const up = await fetch(`${api}/objects?path=${encodeURIComponent('dir/note.txt')}`, {
    method: 'POST', headers: { ...bearer, 'content-type': 'text/plain' }, body: 'panel upload',
  })
  assert.equal(up.status, 201, await up.text())
  r = await srv.admin.request('GET', `${base}/panel/objects?prefix=dir`)
  assert.deepEqual(r.json.map((e) => e.name), ['note.txt'])
  const dl = await fetch(`${api}/object?path=${encodeURIComponent('dir/note.txt')}`, { headers: bearer })
  assert.equal(await dl.text(), 'panel upload')
  r = await srv.admin.request('DELETE', `${base}/panel/object?path=dir%2Fnote.txt`)
  assert.equal(r.status, 204)
  await srv.admin.request('DELETE', `/tokens/${tok.json.id}`)
  r = await srv.admin.request('DELETE', `${base}/panel`)
  assert.equal(r.status, 204)
})
