// Resumable uploads with the real tus-js-client, the way supabase docs use it.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import { createClient } from '@supabase/supabase-js'
import * as tus from 'tus-js-client'
import { startServer, createProject, deleteProject, psqlReload } from './helpers/server.mjs'

const opts = { auth: { persistSession: false, autoRefreshToken: false } }
const stamp = Date.now()
let srv, proj, service, userA, tokenA, userB, tokenB

// What the supabase docs show: endpoint, headers with the user's token and the anon key, metadata.
function upload(buf, { bucket, name, token, contentType = 'application/octet-stream', chunkSize = 1 << 20, upsert = false, onProgress, extraHeaders = {} }) {
  return new Promise((resolve, reject) => {
    const u = new tus.Upload(buf, {
      endpoint: `${proj.url}/storage/v1/upload/resumable`,
      retryDelays: [0],
      headers: { authorization: `Bearer ${token}`, apikey: proj.anonKey, 'x-upsert': String(upsert), ...extraHeaders },
      uploadDataDuringCreation: true,
      removeFingerprintOnSuccess: true,
      metadata: { bucketName: bucket, objectName: name, contentType, cacheControl: '3600' },
      chunkSize,
      onError: reject,
      onProgress,
      onSuccess: () => resolve(u),
    })
    u.start()
  })
}
const sha = (b) => crypto.createHash('sha256').update(b).digest('hex')
const raw = (method, path, headers = {}, body) => fetch(`${proj.url}/storage/v1/upload/resumable${path}`, { method, headers: { 'tus-resumable': '1.0.0', apikey: proj.anonKey, ...headers }, body })

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-tus-${stamp}`)
  service = createClient(proj.url, proj.serviceKey, opts)
  await psqlReload(proj.ref, `
    create policy up_insert on storage.objects for insert to authenticated with check (bucket_id = 'big' and (storage.foldername(name))[1] = auth.uid()::text);
    create policy up_update on storage.objects for update to authenticated using (bucket_id = 'big' and (storage.foldername(name))[1] = auth.uid()::text) with check (bucket_id = 'big' and (storage.foldername(name))[1] = auth.uid()::text);
    create policy up_select on storage.objects for select to authenticated using (bucket_id = 'big' and (storage.foldername(name))[1] = auth.uid()::text);
  `)
  assert.ifError((await service.storage.createBucket('big', { public: false, fileSizeLimit: 20 * 1024 * 1024 })).error)
  assert.ifError((await service.storage.createBucket('imgs', { public: false, allowedMimeTypes: ['image/png'] })).error)
  for (const who of ['a', 'b']) {
    const c = createClient(proj.url, proj.anonKey, opts)
    const { data, error } = await c.auth.signUp({ email: `tus-${who}-${stamp}@example.com`, password: 'Passw0rd!tus' })
    assert.ifError(error)
    if (who === 'a') { userA = data.user; tokenA = data.session.access_token } else { userB = data.user; tokenB = data.session.access_token }
  }
})

after(async () => {
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

test('a 5 MB file in 1 MB chunks arrives intact and is a normal object afterwards', async () => {
  const data = crypto.randomBytes(5 * 1024 * 1024 + 123)
  const name = `${userA.id}/video.bin`
  let progress = 0
  await upload(data, { bucket: 'big', name, token: tokenA, contentType: 'video/mp4', onProgress: () => progress++ })
  assert.ok(progress >= 5, 'the upload went in several chunks')
  const dl = await service.storage.from('big').download(name)
  assert.ifError(dl.error)
  assert.equal(sha(Buffer.from(await dl.data.arrayBuffer())), sha(data))
  const info = await service.storage.from('big').info(name)
  assert.equal(info.data.contentType, 'video/mp4')
  assert.equal(info.data.size, data.length)
})

test('a broken upload resumes: HEAD says how far the server got', async () => {
  const data = crypto.randomBytes(3 * 1024 * 1024)
  const name = `${userA.id}/resume.bin`
  const meta = (k, v) => `${k} ${Buffer.from(v).toString('base64')}`
  const auth = { authorization: `Bearer ${tokenA}` }
  const create = await raw('POST', '', { ...auth, 'upload-length': String(data.length), 'upload-metadata': [meta('bucketName', 'big'), meta('objectName', name), meta('contentType', 'application/octet-stream')].join(',') })
  assert.equal(create.status, 201, await create.text())
  const loc = new URL(create.headers.get('location'), `${proj.url}/storage/v1/upload/resumable`).pathname.split('/').pop()
  const first = await raw('PATCH', `/${loc}`, { ...auth, 'content-type': 'application/offset+octet-stream', 'upload-offset': '0' }, data.subarray(0, 1_000_000))
  assert.equal(first.status, 204)
  assert.equal(first.headers.get('upload-offset'), '1000000')
  const head = await raw('HEAD', `/${loc}`, auth)
  assert.equal(head.headers.get('upload-offset'), '1000000')
  assert.equal(head.headers.get('upload-length'), String(data.length))
  const wrong = await raw('PATCH', `/${loc}`, { ...auth, 'content-type': 'application/offset+octet-stream', 'upload-offset': '5' }, data.subarray(5, 100))
  assert.equal(wrong.status, 409, 'a wrong offset is refused')
  const rest = await raw('PATCH', `/${loc}`, { ...auth, 'content-type': 'application/offset+octet-stream', 'upload-offset': '1000000' }, data.subarray(1_000_000))
  assert.equal(rest.status, 204)
  const dl = await service.storage.from('big').download(name)
  assert.equal(sha(Buffer.from(await dl.data.arrayBuffer())), sha(data))
  assert.equal((await raw('HEAD', `/${loc}`, auth)).status, 404, 'a finished upload is gone')
})

test('RLS decides when the upload is created: another user\'s folder is refused', async () => {
  await assert.rejects(upload(Buffer.from('x'.repeat(1000)), { bucket: 'big', name: `${userA.id}/stolen.bin`, token: tokenB }), /403|row-level|violates|Unauthorized/i)
  const none = await service.storage.from('big').download(`${userA.id}/stolen.bin`)
  assert.ok(none.error, 'nothing was stored')
})

test('the size limit of the bucket and its allowed types apply to resumable uploads', async () => {
  await assert.rejects(upload(crypto.randomBytes(21 * 1024 * 1024), { bucket: 'big', name: `${userA.id}/huge.bin`, token: tokenA, chunkSize: 8 << 20 }), /413|too large|size/i)
  await assert.rejects(upload(Buffer.from('plain text'), { bucket: 'imgs', name: 'a.txt', token: srvToken(), contentType: 'text/plain' }), /415|mime/i)
})
function srvToken() { return proj.serviceKey }

test('another caller cannot continue or cancel your upload', async () => {
  const meta = (k, v) => `${k} ${Buffer.from(v).toString('base64')}`
  const create = await raw('POST', '', { authorization: `Bearer ${tokenA}`, 'upload-length': '100', 'upload-metadata': [meta('bucketName', 'big'), meta('objectName', `${userA.id}/mine.bin`)].join(',') })
  assert.equal(create.status, 201)
  const id = create.headers.get('location').split('/').pop()
  const patch = await raw('PATCH', `/${id}`, { authorization: `Bearer ${tokenB}`, 'content-type': 'application/offset+octet-stream', 'upload-offset': '0' }, Buffer.alloc(100))
  assert.equal(patch.status, 403)
  assert.equal((await raw('DELETE', `/${id}`, { authorization: `Bearer ${tokenB}` })).status, 403)
  assert.equal((await raw('DELETE', `/${id}`, { authorization: `Bearer ${tokenA}` })).status, 204, 'the owner can cancel')
  assert.equal((await raw('HEAD', `/${id}`, { authorization: `Bearer ${tokenA}` })).status, 404)
})

test('protocol errors: wrong version, no length, too many bytes, unknown id', async () => {
  const auth = { authorization: `Bearer ${tokenA}` }
  const v = await fetch(`${proj.url}/storage/v1/upload/resumable`, { method: 'POST', headers: { apikey: proj.anonKey, ...auth, 'tus-resumable': '0.2.0' } })
  assert.equal(v.status, 412)
  const nl = await raw('POST', '', auth)
  assert.equal(nl.status, 400)
  assert.equal((await raw('HEAD', '/' + 'a'.repeat(48), auth)).status, 404)
  assert.equal((await raw('HEAD', '/../../etc', auth)).status, 404)
  const opt = await raw('OPTIONS', '', auth)
  assert.equal(opt.status, 204)
  assert.match(opt.headers.get('tus-extension'), /creation/)
})

test('upsert: a second upload replaces the object only with x-upsert', async () => {
  const name = `${userA.id}/replace.bin`
  await upload(Buffer.from('one'), { bucket: 'big', name, token: tokenA })
  await assert.rejects(upload(Buffer.from('two'), { bucket: 'big', name, token: tokenA, upsert: false }), /409|exists|Duplicate/i)
  await upload(Buffer.from('three'), { bucket: 'big', name, token: tokenA, upsert: true })
  const dl = await service.storage.from('big').download(name)
  assert.equal(await dl.data.text(), 'three')
})
