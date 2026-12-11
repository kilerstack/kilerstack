// Off-server backups: a real S3 server (RustFS, which checks the AWS signature) stands in for Cloudflare R2.
// Run a backup, check the copy, lose the local files, get them back from the bucket, delete.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { BIN, DATA_DIR, INSTANCE, FIRST_PORT, PREFIX } from './helpers/env.mjs'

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

const META_KEY = 'e2e-meta-backup-key-0123456789abcdef'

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
      KILERSTACK_BACKUP_ENCRYPTION_KEY: META_KEY,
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
  // Function files make the backup hold a third part, the functions archive.
  const fnFile = path.join(DATA_DIR, 'functions', proj.ref, 'hello', 'index.ts')
  fs.mkdirSync(path.dirname(fnFile), { recursive: true })
  fs.writeFileSync(fnFile, 'Deno.serve(() => new Response("hi"))')
  const r = await srv.admin.request('POST', `/projects/${proj.ref}/backups`, {})
  assert.ok([200, 201].includes(r.status), r.text)
  assert.equal(r.json.remote, true, 'the backup must be marked as copied')
  assert.ok(r.json.functions_size > 0, 'a functions archive')
  const list = await srv.admin.request('GET', `/backups?ref=${proj.ref}`)
  assert.equal(list.json.backups[0].remote, true)
  assert.ok(inBucket(`e2e/${INSTANCE}/${proj.ref}`) >= 2, 'the dump and the functions archive must be in the bucket')
  assert.equal(inBucket(`e2e/${INSTANCE}/${proj.ref}/${path.basename(r.json.functions_path)}.enc`), 1, 'the functions archive is encrypted')
})

test('local files lost: download and restore fetch them from the bucket', async () => {
  const list = await srv.admin.request('GET', `/backups?ref=${proj.ref}`)
  const b = list.json.backups[0]
  fs.rmSync(path.join(DATA_DIR, b.path))
  fs.rmSync(path.join(DATA_DIR, b.functions_path))
  assert.ok(!fs.existsSync(path.join(DATA_DIR, b.path)))
  const rr = await srv.admin.request('POST', `/backups/${b.id}/restore`, { name: `e2e-offsite-restored-${Date.now()}` })
  assert.ok([200, 201, 202].includes(rr.status), rr.text)
  assert.ok(fs.existsSync(path.join(DATA_DIR, b.path)), 'the dump must be fetched back from the bucket')
  assert.ok(fs.existsSync(path.join(DATA_DIR, b.functions_path)), 'the functions archive must be fetched back and decrypted')
  const ref = rr.json.ref || rr.json.project?.ref
  assert.equal(fs.readFileSync(path.join(DATA_DIR, 'functions', ref, 'hello', 'index.ts'), 'utf8'), 'Deno.serve(() => new Response("hi"))')
  await deleteProject(srv, ref)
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

test('run-all backs up the meta DB, encrypted in the bucket; status and decrypt work', async () => {
  const all = await srv.admin.request('POST', '/backups/run-all', {})
  assert.ok([200, 201].includes(all.status), all.text)
  const meta = all.json.results.find((r) => r.ref === '_meta')
  assert.ok(meta && meta.meta, 'run-all must report the meta DB: ' + all.text)
  assert.equal(meta.error, undefined, all.text)
  assert.equal(meta.meta.remote, true, 'the meta backup must reach the bucket: ' + all.text)
  const prefix = `e2e/${INSTANCE}/_meta/`
  assert.ok(inBucket(prefix) >= 2, 'meta dump and globals must be in the bucket')

  // the bucket copy is encrypted: fetch it, it must not be a pg_dump file, and decrypt opens it
  const list = curlS3(`http://127.0.0.1:${PORT}/${BUCKET}?list-type=2&prefix=${encodeURIComponent(prefix)}`)
  const key = [...list.matchAll(/<Key>([^<]+\.meta\.dump\.enc)<\/Key>/g)].map((m) => m[1]).sort().pop()
  assert.ok(key, list)
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'ks-meta-'))
  const enc = path.join(tmp, 'meta.enc')
  spawnSync('curl', ['-s', '--aws-sigv4', 'aws:amz:us-east-1:s3', '--user', `${AK}:${SK}`, '-o', enc, `http://127.0.0.1:${PORT}/${BUCKET}/${key}`])
  const head = fs.readFileSync(enc).subarray(0, 7).toString()
  assert.equal(head, 'KSENC2\n', 'the bucket copy must be encrypted')
  const out = path.join(tmp, 'meta.dump')
  const r = spawnSync(BIN, ['backup', 'decrypt', enc, out], { encoding: 'utf8', env: { ...process.env, KILERSTACK_BACKUP_ENCRYPTION_KEY: META_KEY } })
  assert.equal(r.status, 0, r.stderr)
  assert.equal(fs.readFileSync(out).subarray(0, 5).toString(), 'PGDMP', 'decrypted file is a pg_dump archive')
  fs.rmSync(tmp, { recursive: true, force: true })

  // project backups are encrypted in the bucket too
  await srv.admin.request('POST', `/projects/${proj.ref}/backups`, {})
  const plist = curlS3(`http://127.0.0.1:${PORT}/${BUCKET}?list-type=2&prefix=${encodeURIComponent(`e2e/${INSTANCE}/${proj.ref}/`)}`)
  const pkeys = [...plist.matchAll(/<Key>([^<]+)<\/Key>/g)].map((m) => m[1])
  assert.ok(pkeys.length > 0 && pkeys.every((k) => k.endsWith('.enc')), 'project objects must be encrypted: ' + pkeys.join(', '))

  const st = await srv.admin.request('GET', '/backups/status')
  assert.equal(st.status, 200, st.text)
  assert.ok(Array.isArray(st.json.problems), st.text)
  const pub = await fetch(`http://127.0.0.1:${FIRST_PORT}/healthz/backup`)
  const pj = await pub.json()
  assert.ok([200, 503].includes(pub.status))
  assert.equal(typeof pj.problems, 'number', 'the public check gives a count, not details')
  assert.ok(!JSON.stringify(pj).includes(proj.ref), 'the public check must not name projects')
})
