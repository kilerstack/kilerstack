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
// The e2e server trusts X-Forwarded-For from a loopback caller, like behind Caddy: each call looks like a new IP.
const ip = () => `198.51.100.${(++n % 250) + 1}`

const call = (path, body, { key = proj.anonKey, extra = {} } = {}) =>
  fetch(`${proj.url}${path}`, {
    method: 'POST',
    headers: { apikey: key, 'content-type': 'application/json', 'x-forwarded-for': ip(), ...extra },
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

test('password sign-in: 10 tries per account, from any number of addresses', async () => {
  for (let i = 0; i < 9; i++) {
    const r = await login(victim, 'wrong-' + i)
    assert.equal(r.status, 400, `try ${i + 1}: ${await r.text()}`)
  }
  const ok = await login(victim, pw) // the 10th try, correct
  assert.equal(ok.status, 200)
  const blocked = await login(victim, pw) // the 11th, from yet another address
  assert.equal(blocked.status, 429)
  assert.ok(Number(blocked.headers.get('retry-after')) > 0, 'Retry-After tells when to retry')
  assert.equal((await blocked.json()).error_code ?? 'over_request_rate_limit', 'over_request_rate_limit')
})

test('another account is not affected, and the case of the address does not matter', async () => {
  const r = await login(other, pw)
  assert.equal(r.status, 200)
  const upper = await login(victim.toUpperCase(), pw)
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

test('mails: 5 per address in 10 minutes (recover), other addresses still work', async () => {
  const mail = `mail-${stamp}@example.com`
  for (let i = 0; i < 5; i++) {
    const r = await call('/auth/v1/recover', { email: mail })
    assert.notEqual(r.status, 429, `mail ${i + 1}`)
  }
  assert.equal((await call('/auth/v1/recover', { email: mail })).status, 429)
  assert.notEqual((await call('/auth/v1/recover', { email: `mail2-${stamp}@example.com` })).status, 429)
})

test('code checks: 10 per address, so a 6-digit code cannot be guessed from many addresses', async () => {
  const addr = `code-${stamp}@example.com`
  let blockedAt = 0
  for (let i = 1; i <= 14; i++) {
    const r = await call('/auth/v1/verify', { type: 'email', email: addr, token: String(100000 + i) })
    if (r.status === 429) { blockedAt = i; break }
  }
  assert.equal(blockedAt, 11, 'the 11th check must be refused')
})
