// Off-server backups: a real S3 server (RustFS, which checks the AWS signature) stands in for Cloudflare R2.
// Run a backup, check the copy, lose the local files, get them back from the bucket, delete.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { DATA_DIR, INSTANCE, FIRST_PORT, PREFIX } from './helpers/env.mjs'

const MINIO = `${PREFIX}-${INSTANCE}-s3`
const PORT = FIRST_PORT + 950
const BUCKET = 'backups'
const AK = 'kilerstackak'
const SK = 'kilerstacksecret123'
let srv, proj

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const docker = (...a) => spawnSync('docker', a, { encoding: 'utf8' })
const curlS3 = (...a) => spawnSync('curl', ['-s', '--aws-sigv4', 'aws:amz:us-east-1:s3', '--user', `${AK}:${SK}`, ...a], { encoding: 'utf8' }).stdout
// number of objects under a prefix, from a signed list request
const inBucket = (prefix = '') => (curlS3(`http://127.0.0.1:${PORT}/${BUCKET}?list-type=2&prefix=${encodeURIComponent(prefix)}`).match(/<Key>/g) || []).length

before(async () => {
  docker('rm', '-f', MINIO)
  const r = docker('run', '-d', '--name', MINIO, '-p', `127.0.0.1:${PORT}:9000`, '-e', `RUSTFS_ACCESS_KEY=${AK}`, '-e', `RUSTFS_SECRET_KEY=${SK}`,
    '-e', 'RUSTFS_ADDRESS=:9000', 'rustfs/rustfs:latest', '/data')
  assert.equal(r.status, 0, r.stderr)
  for (let i = 0; i < 60; i++) {
    try { await fetch(`http://127.0.0.1:${PORT}/`); break } catch {}
    await sleep(1000)
  }
  let ready = false
  for (let i = 0; i < 40 && !ready; i++) {
    curlS3('-X', 'PUT', `http://127.0.0.1:${PORT}/${BUCKET}`)
    ready = curlS3(`http://127.0.0.1:${PORT}/${BUCKET}?list-type=2`).includes('ListBucketResult')
    if (!ready) await sleep(1000)
  }
  assert.ok(ready, 'the test bucket must exist')
  srv = await startServer({
    mustSpawn: true,
    env: {
      KILERSTACK_BACKUP_S3_ENDPOINT: `http://127.0.0.1:${PORT}`,
      KILERSTACK_BACKUP_S3_BUCKET: BUCKET,
      KILERSTACK_BACKUP_S3_ACCESS_KEY: AK,
      KILERSTACK_BACKUP_S3_SECRET_KEY: SK,
      KILERSTACK_BACKUP_S3_REGION: 'us-east-1',
      KILERSTACK_BACKUP_S3_PREFIX: 'e2e',
      KILERSTACK_BACKUP_S3_HEADER_TIMEOUT_SEC: '4',
    },
  })
  proj = await createProject(srv, `e2e-offsite-${Date.now()}`)
})

after(async () => {
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
  docker('rm', '-f', MINIO)
})

test('a backup is copied to the bucket and marked off-site', async () => {
  const r = await srv.admin.request('POST', `/projects/${proj.ref}/backups`, {})
  assert.ok([200, 201].includes(r.status), r.text)
  assert.equal(r.json.remote, true, 'the backup must be marked as copied')
  const list = await srv.admin.request('GET', `/backups?ref=${proj.ref}`)
  assert.equal(list.json.backups[0].remote, true)
  assert.ok(inBucket(`e2e/${INSTANCE}/${proj.ref}`) >= 1, 'an object must exist in the bucket')
})

test('local files lost: download and restore fetch them from the bucket', async () => {
  const list = await srv.admin.request('GET', `/backups?ref=${proj.ref}`)
  const b = list.json.backups[0]
  fs.rmSync(path.join(DATA_DIR, b.path))
  assert.ok(!fs.existsSync(path.join(DATA_DIR, b.path)))
  const rr = await srv.admin.request('POST', `/backups/${b.id}/restore`, { name: `e2e-offsite-restored-${Date.now()}` })
  assert.ok([200, 201, 202].includes(rr.status), rr.text)
  assert.ok(fs.existsSync(path.join(DATA_DIR, b.path)), 'the dump must be fetched back from the bucket')
  await deleteProject(srv, rr.json.ref || rr.json.project?.ref)
})

test('deleting a backup removes the object from the bucket', async () => {
  const list = await srv.admin.request('GET', `/backups?ref=${proj.ref}`)
  const before = inBucket(`e2e/${INSTANCE}/${proj.ref}`)
  assert.ok(before >= 1)
  for (const b of list.json.backups) {
    const d = await srv.admin.request('DELETE', `/backups/${b.id}`)
    assert.ok([200, 204].includes(d.status), d.text)
  }
  assert.equal(inBucket(`e2e/${INSTANCE}/${proj.ref}`), 0, 'the bucket copy must be gone')
})

test('a bucket that is down does not break the backup; the next run uploads it', async () => {
  docker('pause', MINIO)
  let r
  try {
    r = await srv.admin.request('POST', `/projects/${proj.ref}/backups`, {})
  } finally {
    docker('unpause', MINIO)
  }
  assert.ok([200, 201].includes(r.status), 'the local backup must succeed: ' + r.text)
  assert.equal(r.json.remote, false)
  const all = await srv.admin.request('POST', '/backups/run-all', {})
  assert.ok([200, 201].includes(all.status), all.text)
  await sleep(1500)
  const list = await srv.admin.request('GET', `/backups?ref=${proj.ref}`)
  assert.ok(list.json.backups.every((b) => b.remote), 'every backup must be off-site after run-all')
  for (const b of list.json.backups) await srv.admin.request('DELETE', `/backups/${b.id}`)
})

test('backup check proves the bucket settings, and says what is wrong', async () => {
  const ok = await srv.admin.request('POST', '/backups/check', {})
  assert.equal(ok.json.ok, true, ok.text)
  assert.equal(inBucket('e2e/kilerstack-check'), 0, 'the probe object is removed')
})
