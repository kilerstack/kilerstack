// Per-account rate limits: many addresses, one account. The per-IP limit cannot see it.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'

let srv, proj
const stamp = Date.now()
const victim = `victim-${stamp}@example.com`
const other = `other-${stamp}@example.com`
const pw = 'Passw0rd!account-limit'
let n = 0
// The e2e server trusts X-Forwarded-For from a loopback caller, like behind Caddy.
// ip() gives a new address on every call; a fixed string pins one source.
const ip = () => `198.51.100.${(++n % 250) + 1}`

const call = (path, body, { key = proj.anonKey, from = ip(), extra = {} } = {}) =>
  fetch(`${proj.url}${path}`, {
    method: 'POST',
    headers: { apikey: key, 'content-type': 'application/json', 'x-forwarded-for': from, ...extra },
    body: JSON.stringify(body),
  })
const login = (email, password, o) => call('/auth/v1/token?grant_type=password', { email, password }, o)

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-acct-${stamp}`)
  for (const e of [victim, other]) {
    const r = await call('/auth/v1/signup', { email: e, password: pw })
    assert.equal(r.status, 200, await r.text())
  }
})

after(async () => {
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

test('password sign-in: an attacker from one address cannot lock the owner out', async () => {
  const attacker = '203.0.113.10'
  for (let i = 0; i < 10; i++) {
    const r = await login(victim, 'wrong-' + i, { from: attacker })
    assert.equal(r.status, 400, `try ${i + 1}: ${await r.text()}`)
  }
  const blocked = await login(victim, pw, { from: attacker }) // 11th from the same source
  assert.equal(blocked.status, 429)
  assert.ok(Number(blocked.headers.get('retry-after')) > 0, 'Retry-After tells when to retry')
  assert.equal((await blocked.json()).error_code ?? 'over_request_rate_limit', 'over_request_rate_limit')
  const owner = await login(victim, pw, { from: '203.0.113.20' })
  assert.equal(owner.status, 200, 'the owner, from another address, still signs in')
  const v6 = await login(victim, 'wrong', { from: '2001:db8:aa:bb:1::1' })
  assert.equal(v6.status, 400)
})

test('password sign-in: successes do not count, and a success clears the failures of its source', async () => {
  const from = '203.0.113.30'
  for (let round = 0; round < 3; round++) {
    for (let i = 0; i < 9; i++) assert.equal((await login(other, 'wrong', { from })).status, 400)
    assert.equal((await login(other, pw, { from })).status, 200, `round ${round}: a success after 9 failures`)
  }
})

test('password sign-in: an attack spread over many addresses still hits the account limit (50)', async () => {
  const target = `spread-${stamp}@example.com`
  assert.equal((await call('/auth/v1/signup', { email: target, password: pw })).status, 200)
  let blockedAt = 0
  for (let i = 1; i <= 55; i++) {
    const r = await login(target, 'wrong-' + i)
    if (r.status === 429) { blockedAt = i; break }
  }
  assert.equal(blockedAt, 51, 'the 51st failure from new addresses must be refused')
})

test('another account is not affected, and the case of the address does not matter', async () => {
  const from = '203.0.113.10' // the source that is locked for the victim
  const r = await login(`other2-${stamp}@example.com`, pw, { from })
  assert.notEqual(r.status, 429, 'another account from the same source works')
  const upper = await login(victim.toUpperCase(), pw, { from })
  assert.equal(upper.status, 429, 'ALICE@x and alice@x are one account')
})

test('service_role is a trusted server and is not limited', async () => {
  const r = await login(victim, pw, { key: proj.serviceKey })
  assert.notEqual(r.status, 429)
})

test('refresh tokens carry no address and are not limited by account', async () => {
  const r = await call('/auth/v1/token?grant_type=refresh_token', { refresh_token: 'nope' })
  assert.notEqual(r.status, 429)
})

test('mails: 5 per address and source in 10 minutes, 15 from all sources', async () => {
  const mail = `mail-${stamp}@example.com`
  const from = '203.0.113.40'
  for (let i = 0; i < 5; i++) {
    const r = await call('/auth/v1/recover', { email: mail }, { from })
    assert.notEqual(r.status, 429, `mail ${i + 1}`)
  }
  assert.equal((await call('/auth/v1/recover', { email: mail }, { from })).status, 429)
  assert.notEqual((await call('/auth/v1/recover', { email: mail })).status, 429, 'another source still works')
  let blockedAt = 0
  for (let i = 1; i <= 12; i++) {
    if ((await call('/auth/v1/recover', { email: mail })).status === 429) { blockedAt = i; break }
  }
  assert.equal(blockedAt, 10, '15 mails in all (5 + 1 + 9), the next is refused')
  assert.notEqual((await call('/auth/v1/recover', { email: `mail2-${stamp}@example.com` })).status, 429)
})

test('code checks: 10 per address and source, 30 from all sources', async () => {
  const addr = `code-${stamp}@example.com`
  const from = '203.0.113.50'
  let blockedAt = 0
  for (let i = 1; i <= 14; i++) {
    const r = await call('/auth/v1/verify', { type: 'email', email: addr, token: String(100000 + i) }, { from })
    if (r.status === 429) { blockedAt = i; break }
  }
  assert.equal(blockedAt, 11, 'the 11th check from one source must be refused')
  blockedAt = 0
  for (let i = 1; i <= 25; i++) {
    const r = await call('/auth/v1/verify', { type: 'email', email: addr, token: String(200000 + i) })
    if (r.status === 429) { blockedAt = i; break }
  }
  assert.equal(blockedAt, 21, '30 failed checks in all, then the account is refused')
})
