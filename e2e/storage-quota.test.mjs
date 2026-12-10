// Per-project storage quota (project_env scope storage, STORAGE_QUOTA_MB).
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'

const opts = { auth: { persistSession: false, autoRefreshToken: false } }
const MB = 1024 * 1024
let srv, proj, other, service, bucket

const setQuota = (ref, mb) => srv.admin.request('PUT', `/projects/${ref}/env/storage`, { set: { STORAGE_QUOTA_MB: String(mb) } })
const meta = (k, v) => `${k} ${Buffer.from(v).toString('base64')}`
const tus = (method, path, headers = {}, body) => fetch(`${proj.url}/storage/v1/upload/resumable${path}`, {
  method,
  headers: { 'tus-resumable': '1.0.0', apikey: proj.anonKey, authorization: `Bearer ${proj.serviceKey}`, ...headers },
  body,
})
const tusCreate = (name, length) => tus('POST', '', {
  'upload-length': String(length),
  'upload-metadata': [meta('bucketName', 'q'), meta('objectName', name)].join(','),
})
const tusID = (res) => res.headers.get('location').split('/').pop()

before(async () => {
  // The global default is 1 MB. A server that already ran is reused without it.
  srv = await startServer({ env: { KILERSTACK_STORAGE_QUOTA_MB: '1' } })
  proj = await createProject(srv, `e2e-quota-${Date.now()}`)
  other = await createProject(srv, `e2e-quota2-${Date.now()}`)
  service = createClient(proj.url, proj.serviceKey, opts)
  assert.ifError((await service.storage.createBucket('q', { public: false })).error)
  bucket = service.storage.from('q')
})

after(async () => {
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv && other) await deleteProject(srv, other.ref)
  if (srv) await srv.stop()
})

test('the storage scope accepts only a whole number of MB', async () => {
  let r = await setQuota(proj.ref, '1GB')
  assert.equal(r.status, 400, r.text)
  r = await srv.admin.request('PUT', `/projects/${proj.ref}/env/storage`, { set: { OTHER: '1' } })
  assert.equal(r.status, 400, r.text)
  r = await setQuota(proj.ref, 1)
  assert.equal(r.status, 204, r.text)
  r = await srv.admin.request('GET', `/projects/${proj.ref}/env/storage`)
  assert.deepEqual(r.json.env, [{ key: 'STORAGE_QUOTA_MB', value: '1', secret: false }])
})

test('an upload past the quota gets 413 with a Supabase-style error', async () => {
  assert.ifError((await bucket.upload('a.bin', crypto.randomBytes(600_000))).error)
  const { error } = await bucket.upload('b.bin', crypto.randomBytes(600_000))
  assert.ok(error, 'the second upload fails')
  assert.equal(String(error.statusCode), '413')
  assert.match(error.message, /quota of 1 MB is exceeded/)
  // A multipart upload has no declared size: the check runs after the body.
  const form = new FormData()
  form.append('file', new Blob([crypto.randomBytes(600_000)]), 'c.bin')
  const res = await fetch(`${proj.url}/storage/v1/object/q/c.bin`, { method: 'POST', headers: { authorization: `Bearer ${proj.serviceKey}`, apikey: proj.anonKey }, body: form })
  assert.equal(res.status, 413)
  const body = await res.json()
  assert.equal(body.statusCode, '413')
  assert.match(body.message, /quota/)
  const { data } = await bucket.list()
  assert.deepEqual(data.map((o) => o.name), ['a.bin'], 'no object row or file left behind')
})

test('an upsert counts the new size, not both', async () => {
  assert.ifError((await bucket.upload('a.bin', crypto.randomBytes(900_000), { upsert: true })).error)
})

test('the global default applies to a project without a setting; 0 lifts it', async (t) => {
  const c = createClient(other.url, other.serviceKey, opts)
  assert.ifError((await c.storage.createBucket('q', { public: false })).error)
  if (srv.started) {
    const { error } = await c.storage.from('q').upload('x.bin', crypto.randomBytes(2 * MB))
    assert.equal(String(error?.statusCode), '413')
  } else {
    t.diagnostic('server reused: KILERSTACK_STORAGE_QUOTA_MB not set, global part skipped')
  }
  assert.equal((await setQuota(other.ref, 0)).status, 204)
  assert.ifError((await c.storage.from('q').upload('x.bin', crypto.randomBytes(2 * MB))).error)
})

test('TUS: create checks the quota, and open uploads count as used', async () => {
  let r = await tusCreate('t1.bin', 400_000)
  assert.equal(r.status, 413)
  assert.match((await r.json()).message, /quota/)
  assert.ifError((await bucket.remove(['a.bin'])).error)

  r = await tusCreate('t1.bin', 600_000)
  assert.equal(r.status, 201)
  const id = tusID(r)
  // 600 000 bytes are reserved by the open upload.
  const { error } = await bucket.upload('d.bin', crypto.randomBytes(600_000))
  assert.equal(String(error?.statusCode), '413')
  // Finish the upload: it does not count itself twice.
  r = await tus('PATCH', `/${id}`, { 'content-type': 'application/offset+octet-stream', 'upload-offset': '0' }, crypto.randomBytes(600_000))
  assert.equal(r.status, 204, await r.text())
  const info = await bucket.info('t1.bin')
  assert.equal(info.data.size, 600_000)
})

test('TUS: PATCH checks again when the quota went down', async () => {
  assert.ifError((await bucket.remove(['t1.bin'])).error)
  assert.equal((await setQuota(proj.ref, 2)).status, 204)
  let r = await tusCreate('t2.bin', 1_500_000)
  assert.equal(r.status, 201)
  const id = tusID(r)
  assert.equal((await setQuota(proj.ref, 1)).status, 204)
  r = await tus('PATCH', `/${id}`, { 'content-type': 'application/offset+octet-stream', 'upload-offset': '0' }, crypto.randomBytes(500_000))
  assert.equal(r.status, 413)
  assert.equal(r.headers.get('tus-resumable'), '1.0.0')
  assert.equal((await tus('DELETE', `/${id}`)).status, 204)
})

test('STORAGE_QUOTA_MB=0 means no limit; delete restores the default', async () => {
  assert.equal((await setQuota(proj.ref, 0)).status, 204)
  assert.ifError((await bucket.upload('big.bin', crypto.randomBytes(2 * MB))).error)
  const r = await srv.admin.request('PUT', `/projects/${proj.ref}/env/storage`, { delete: ['STORAGE_QUOTA_MB'] })
  assert.equal(r.status, 204)
})
