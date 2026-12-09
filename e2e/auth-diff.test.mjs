// Differential test for built-in auth. Two projects run the same flows: one with GoTrue in a container
// (auth_mode container), one with GoTrue inside the kilerstack process (auth_mode builtin). Both use the
// same settings, the same SMTP sink and the same requests. The test compares status codes, the set of
// response headers and the shape of every body and mail. Ids, times, tokens and codes are ignored: they
// are replaced by their type. Values that clients read (error codes, messages, token_type, providers,
// factor status) are compared as they are.
//
// It runs in both modes of the suite: the explicit auth_mode of each project does not depend on
// KILERSTACK_AUTH. Mail tests need the containers to reach this machine (see helpers/smtp-sink.mjs).
import crypto from 'node:crypto'
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { startSmtpSink, decodeQP } from './helpers/smtp-sink.mjs'

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const PW = 'Passw0rd!diff1'
const stamp = Date.now().toString(36)

let srv, sink
const P = {} // { container, builtin } -> project

// ---- helpers ------------------------------------------------------------------------------------

// Values that stay in a shape because a client reads them.
const KEEP = new Set(['error_code', 'msg', 'message', 'error', 'error_description', 'token_type', 'role', 'aud', 'provider',
  'providers', 'factor_type', 'status', 'type', 'friendly_name', 'email', 'expires_in', 'name', 'authentication_method', 'amr'])

/** Replace every leaf by its type, except for the keys in KEEP. Arrays keep their length class (0, 1, many). */
export function shape(v, key = '') {
  if (KEEP.has(key) && (v === null || typeof v !== 'object')) return v
  if (Array.isArray(v)) {
    const n = v.length === 0 ? 'empty' : v.length === 1 ? 'one' : 'many'
    return { _array: n, items: v.length ? shape(v[0], key) : null }
  }
  if (v && typeof v === 'object') {
    return Object.fromEntries(Object.keys(v).sort().map((k) => [k, shape(v[k], k)]))
  }
  if (v === null) return 'null'
  if (typeof v === 'string') return v === '' ? '' : 'string'
  return typeof v
}

const IGNORED_HEADERS = new Set(['date', 'content-length', 'connection', 'keep-alive', 'transfer-encoding', 'x-request-id', 'sb-request-id'])
const headerNames = (h) => [...h.keys()].map((k) => k.toLowerCase()).filter((k) => !IGNORED_HEADERS.has(k)).sort()

/** One call. Returns what the comparison needs: status, header names, body shape, redirect shape. */
async function call(p, method, path, { body, token, apikey = p.anonKey, headers = {}, raw = false } = {}) {
  const h = { ...headers }
  if (apikey) h.apikey = apikey
  if (token) h.authorization = `Bearer ${token}`
  if (body !== undefined) h['content-type'] = 'application/json'
  const r = await fetch(`${p.url}/auth/v1${path}`, { method, headers: h, body: body === undefined ? undefined : (raw ? body : JSON.stringify(body)), redirect: 'manual' })
  const text = await r.text()
  let json = null
  try { json = JSON.parse(text) } catch { /* not JSON */ }
  const out = { status: r.status, headers: headerNames(r.headers), json, text }
  const loc = r.headers.get('location')
  if (loc) out.location = loc
  return out
}

/** What the comparison sees of a call. */
function seen(r) {
  const o = { status: r.status, headers: r.headers, body: r.json !== null ? shape(r.json) : (r.text ? 'text' : 'empty') }
  if (r.location) o.location = shapeURL(r.location)
  return o
}

/** A URL without ids: origin and path stay, every query/fragment value becomes its key, except the ones a client reads. */
const READ_PARAMS = new Set(['type', 'provider', 'response_type', 'scope', 'error', 'error_code', 'error_description', 'token_type', 'expires_in'])
function shapeURL(u) {
  let url
  try { url = new URL(u) } catch { return 'invalid-url' }
  // the host differs by project (path mode) only in the ref
  const path = url.pathname.replace(/\/p\/[a-z]+\//, '/p/<ref>/')
  const part = (s) => [...new URLSearchParams(s)].map(([k, v]) => (READ_PARAMS.has(k) ? `${k}=${v}` : k)).sort()
  const query = part(url.search.slice(1)).map((x) => x.replace(/(redirect_uri|redirect_to)$/, '$1')) // keys only
  const frag = part(url.hash.slice(1))
  // host mode names the project in the host: <ref>.<base domain>
  const origin = /127\.0\.0\.1|localhost/.test(url.origin) ? '<gateway>' : url.origin.replace(/\/\/[a-z]{20}\./, '//<ref>.')
  return `${origin}${path}?${query.join('&')}#${frag.join('&')}`
}

/** Run fn once per project, return both observations. */
async function both(fn) {
  const a = await fn(P.container, 'container')
  const b = await fn(P.builtin, 'builtin')
  return [a, b]
}

function same(name, [a, b]) {
  assert.deepEqual(b, a, `${name}: builtin differs from container`)
}

// ---- TOTP (RFC 6238) ----------------------------------------------------------------------------

function base32Decode(s) {
  const alpha = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'
  let bits = ''
  for (const c of s.replace(/=+$/, '').toUpperCase()) bits += alpha.indexOf(c).toString(2).padStart(5, '0')
  const bytes = []
  for (let i = 0; i + 8 <= bits.length; i += 8) bytes.push(parseInt(bits.slice(i, i + 8), 2))
  return Buffer.from(bytes)
}
function totp(secret, at = Date.now()) {
  const counter = Buffer.alloc(8)
  counter.writeBigUInt64BE(BigInt(Math.floor(at / 1000 / 30)))
  const h = crypto.createHmac('sha1', base32Decode(secret)).update(counter).digest()
  const off = h[h.length - 1] & 0xf
  const code = (h.readUInt32BE(off) & 0x7fffffff) % 1_000_000
  return String(code).padStart(6, '0')
}

// ---- mail ---------------------------------------------------------------------------------------

/** The newest mail to `to` after `since`. */
async function mailTo(to, since = 0, ms = 20000) {
  return sink.waitFor((m) => m.to.some((t) => t.toLowerCase() === to.toLowerCase()) && m.at > since, ms)
}
function subjectOf(m) {
  const line = m.raw.split(/\r?\n/).find((l) => /^subject:/i.test(l)) || ''
  return line.replace(/^subject:\s*/i, '').trim()
}
function linksIn(m) {
  return [...decodeQP(m.raw).matchAll(/https?:\/\/[^\s"'<>)]+/g)].map((x) => x[0].replace(/&amp;/g, '&'))
}
/** Mail without ids: subject, sender, the shape of each link, the text with links and 6 digit codes masked. */
function mailShape(m) {
  const body = decodeQP(m.raw).split(/\r?\n\r?\n/).slice(1).join('\n\n')
  const text = body
    .replace(/https?:\/\/[^\s"'<>)]+/g, '<url>')
    .replace(/\b\d{6}\b/g, '<code>')
    .replace(/\s+/g, ' ')
    .replace(/[A-Za-z0-9+/=]{20,}/g, '<blob>')
  return { from: m.from, subject: subjectOf(m), links: linksIn(m).map(shapeURL).sort(), text }
}
/** Follow the mail link through the gateway of the project, whatever host the mail names. */
async function follow(p, link) {
  const lu = new URL(link)
  const gw = new URL(p.url)
  const r = await fetch(`${gw.origin}${gw.pathname}/auth/v1/verify${lu.search}`, { redirect: 'manual' })
  await r.text()
  return { status: r.status, location: r.headers.get('location') }
}
const fragmentOf = (loc) => new URLSearchParams(new URL(loc).hash.slice(1))

// ---- setup --------------------------------------------------------------------------------------

before(async () => {
  srv = await startServer()
  sink = await startSmtpSink()
  for (const mode of ['container', 'builtin']) {
    const p = await createProject(srv, `authdiff-${mode}`, { confirm_email: true, auth_mode: mode })
    const d = await srv.admin.request('GET', `/projects/${p.ref}`)
    assert.equal(d.json.auth_mode, mode)
    const set = await srv.admin.request('PUT', `/projects/${p.ref}/env/auth`, {
      set: {
        GOTRUE_SMTP_HOST: sink.host, GOTRUE_SMTP_PORT: String(sink.port),
        GOTRUE_SMTP_ADMIN_EMAIL: 'no-reply@example.com', GOTRUE_SMTP_SENDER_NAME: 'Diff',
        GOTRUE_URI_ALLOW_LIST: 'https://app.example.com/**,myapp://**',
        GOTRUE_EXTERNAL_GITHUB_ENABLED: 'true', GOTRUE_EXTERNAL_GITHUB_CLIENT_ID: 'diff-client',
        GOTRUE_EXTERNAL_GITHUB_SECRET: 'diff-secret', GOTRUE_EXTERNAL_GITHUB_REDIRECT_URI: `${p.url}/auth/v1/callback`,
        GOTRUE_MFA_MAX_ENROLLED_FACTORS: '10',
        GOTRUE_SMTP_MAX_FREQUENCY: '1s',
      },
    })
    assert.equal(set.status, 204, set.text)
    P[mode] = p
  }
  await sleep(500)
})

after(async () => {
  for (const p of Object.values(P)) await deleteProject(srv, p.ref).catch(() => {})
  sink?.stop()
  await srv?.stop()
})

// ---- the flows ----------------------------------------------------------------------------------

test('both projects run the mode they were created with', async () => {
  for (const [mode, p] of Object.entries(P)) {
    const r = await srv.admin.request('GET', `/projects/${p.ref}`)
    assert.equal(r.json.auth_mode, mode)
    assert.equal(r.json.containers.auth, 'running')
  }
  const b = await srv.admin.request('GET', `/projects/${P.builtin.ref}/auth-env`)
  assert.equal(b.json.mode, 'builtin')
  assert.equal(b.json.env.GOTRUE_SMTP_HOST, sink.host)
  assert.equal(b.json.env.GOTRUE_JWT_SECRET, '', 'secrets are blanked')
})

test('settings, health and unknown routes answer the same', async () => {
  same('settings', await both(async (p) => seen(await call(p, 'GET', '/settings'))))
  same('settings without apikey', await both(async (p) => seen(await call(p, 'GET', '/settings', { apikey: '' }))))
  same('health', await both(async (p) => seen(await call(p, 'GET', '/health'))))
  same('unknown route', await both(async (p) => seen(await call(p, 'GET', '/nope'))))
  same('wrong method', await both(async (p) => seen(await call(p, 'GET', '/token'))))
  same('jwks', await both(async (p) => seen(await call(p, 'GET', '/.well-known/jwks.json'))))
})

test('sign up with confirm-email: user without session, confirmation mail, verify link logs in', async () => {
  const email = `su-${stamp}@example.com`
  const out = await both(async (p) => {
    const t0 = Date.now() - 1
    const su = await call(p, 'POST', '/signup', { body: { email, password: PW, data: { name: 'Diff' } } })
    const early = await call(p, 'POST', '/token?grant_type=password', { body: { email, password: PW } })
    const dup = await call(p, 'POST', '/signup', { body: { email, password: PW } })
    const mail = await mailTo(email, t0)
    const link = linksIn(mail).find((l) => /verify/.test(l))
    const v = await follow(p, link)
    const frag = fragmentOf(v.location)
    const login = await call(p, 'POST', '/token?grant_type=password', { body: { email, password: PW } })
    return {
      signup: seen(su), early: seen(early), duplicate: seen(dup), mail: mailShape(mail),
      verify: { status: v.status, location: shapeURL(v.location), type: frag.get('type'), token_type: frag.get('token_type') },
      login: seen(login),
    }
  })
  same('signup flow', out)
  assert.equal(out[1].login.status, 200)
})

test('sign in, refresh token, get and update user', async () => {
  const email = `si-${stamp}@example.com`
  const out = await both(async (p) => {
    const svc = await call(p, 'POST', '/admin/users', { apikey: p.serviceKey, token: p.serviceKey, body: { email, password: PW, email_confirm: true } })
    assert.equal(svc.status, 200, svc.text)
    const bad = await call(p, 'POST', '/token?grant_type=password', { body: { email, password: 'wrong-password-1' } })
    const unknown = await call(p, 'POST', '/token?grant_type=password', { body: { email: `nobody-${stamp}@example.com`, password: PW } })
    const noGrant = await call(p, 'POST', '/token', { body: { email, password: PW } })
    const si = await call(p, 'POST', '/token?grant_type=password', { body: { email, password: PW } })
    const rt = si.json.refresh_token
    const ref1 = await call(p, 'POST', '/token?grant_type=refresh_token', { body: { refresh_token: rt } })
    const ref2 = await call(p, 'POST', '/token?grant_type=refresh_token', { body: { refresh_token: ref1.json.refresh_token } })
    const badRef = await call(p, 'POST', '/token?grant_type=refresh_token', { body: { refresh_token: 'not-a-token' } })
    const tok = ref2.json.access_token
    const get = await call(p, 'GET', '/user', { token: tok })
    const noAuth = await call(p, 'GET', '/user', {})
    const upd = await call(p, 'PUT', '/user', { token: tok, body: { data: { theme: 'dark' } } })
    const weak = await call(p, 'PUT', '/user', { token: tok, body: { password: '123' } })
    const upPw = await call(p, 'PUT', '/user', { token: tok, body: { password: 'Another-Passw0rd!9' } })
    const again = await call(p, 'POST', '/token?grant_type=password', { body: { email, password: 'Another-Passw0rd!9' } })
    const out = await call(p, 'POST', '/logout', { token: tok })
    const afterOut = await call(p, 'POST', '/token?grant_type=refresh_token', { body: { refresh_token: ref2.json.refresh_token } })
    return Object.fromEntries(Object.entries({ bad, unknown, noGrant, si, ref1, ref2, badRef, get, noAuth, upd, weak, upPw, again, out, afterOut }).map(([k, v]) => [k, seen(v)]))
  })
  same('sign in flow', out)
  assert.equal(out[1].si.status, 200)
  assert.equal(out[1].weak.status, 422)
})

test('password recovery by mail', async () => {
  const email = `rec-${stamp}@example.com`
  const out = await both(async (p) => {
    await call(p, 'POST', '/admin/users', { apikey: p.serviceKey, token: p.serviceKey, body: { email, password: PW, email_confirm: true } })
    const t0 = Date.now() - 1
    const rec = await call(p, 'POST', '/recover?redirect_to=https://app.example.com/reset', { body: { email } })
    const mail = await mailTo(email, t0)
    const link = linksIn(mail).find((l) => /verify/.test(l))
    const v = await follow(p, link)
    const frag = fragmentOf(v.location)
    const upd = await call(p, 'PUT', '/user', { token: frag.get('access_token'), body: { password: 'Recovered-Passw0rd!2' } })
    const login = await call(p, 'POST', '/token?grant_type=password', { body: { email, password: 'Recovered-Passw0rd!2' } })
    const unknown = await call(p, 'POST', '/recover', { body: { email: `nobody-rec-${stamp}@example.com` } })
    const reuse = await follow(p, link)
    return { rec: seen(rec), mail: mailShape(mail), verify: { status: v.status, location: shapeURL(v.location), type: frag.get('type') }, upd: seen(upd), login: seen(login), unknown: seen(unknown), reuse: { status: reuse.status, location: shapeURL(reuse.location) } }
  })
  same('recovery flow', out)
  assert.equal(out[1].login.status, 200)
})

test('magic link and e-mail OTP', async () => {
  const email = `otp-${stamp}@example.com`
  const out = await both(async (p) => {
    await call(p, 'POST', '/admin/users', { apikey: p.serviceKey, token: p.serviceKey, body: { email, password: PW, email_confirm: true } })
    const t0 = Date.now() - 1
    const otp = await call(p, 'POST', '/otp', { body: { email, create_user: false } })
    const mail = await mailTo(email, t0)
    // the default template carries a link, not the code: take the code from the admin API
    const gl = await call(p, 'POST', '/admin/generate_link', { apikey: p.serviceKey, token: p.serviceKey, body: { type: 'magiclink', email } })
    const code = gl.json.email_otp
    const bad = await call(p, 'POST', '/verify', { body: { type: 'email', email, token: '000000' } })
    const ok = await call(p, 'POST', '/verify', { body: { type: 'email', email, token: code } })
    const noUser = await call(p, 'POST', '/otp', { body: { email: `nobody-otp-${stamp}@example.com`, create_user: false } })
    await sleep(1100)
    const t1 = Date.now() - 1
    const ml = await call(p, 'POST', '/magiclink', { body: { email } })
    const mail2 = await mailTo(email, t1)
    const link = linksIn(mail2).find((l) => /verify/.test(l))
    const v = await follow(p, link)
    return { otp: seen(otp), mail: mailShape(mail), bad: seen(bad), ok: seen(ok), noUser: seen(noUser), ml: seen(ml), mail2: mailShape(mail2), verify: { status: v.status, location: shapeURL(v.location), type: fragmentOf(v.location).get('type') } }
  })
  same('otp flow', out)
  assert.equal(out[1].ok.status, 200)
})

test('OAuth authorize redirect and callback errors', async () => {
  const out = await both(async (p) => {
    const authz = await call(p, 'GET', '/authorize?provider=github&redirect_to=https://app.example.com/cb', { apikey: '' })
    const disabled = await call(p, 'GET', '/authorize?provider=google', { apikey: '' })
    const unknown = await call(p, 'GET', '/authorize?provider=nonesuch', { apikey: '' })
    const badState = await call(p, 'GET', '/callback?code=abc&state=bad', { apikey: '' })
    const bounced = await call(p, 'GET', '/callback?error=access_denied&error_description=nope&state=bad', { apikey: '' })
    const o = { authz: seen(authz), disabled: seen(disabled), unknown: seen(unknown), badState: seen(badState), bounced: seen(bounced) }
    o.authzHost = new URL(authz.location).origin
    o.authzParams = [...new URL(authz.location).searchParams.keys()].sort()
    o.client = new URL(authz.location).searchParams.get('client_id')
    return o
  })
  same('oauth flow', out)
  assert.equal(out[1].authz.status, 302)
  assert.equal(out[1].authzHost, 'https://github.com')
})

test('MFA: enroll, challenge, verify, wrong code, unenroll', async () => {
  const email = `mfa-${stamp}@example.com`
  const out = await both(async (p) => {
    await call(p, 'POST', '/admin/users', { apikey: p.serviceKey, token: p.serviceKey, body: { email, password: PW, email_confirm: true } })
    const si = await call(p, 'POST', '/token?grant_type=password', { body: { email, password: PW } })
    const tok = si.json.access_token
    const enroll = await call(p, 'POST', '/factors', { token: tok, body: { factor_type: 'totp', friendly_name: 'phone', issuer: 'Diff' } })
    const id = enroll.json.id
    const secret = enroll.json.totp.secret
    const ch = await call(p, 'POST', `/factors/${id}/challenge`, { token: tok, body: {} })
    const wrong = await call(p, 'POST', `/factors/${id}/verify`, { token: tok, body: { challenge_id: ch.json.id, code: '000000' } })
    const ch2 = await call(p, 'POST', `/factors/${id}/challenge`, { token: tok, body: {} })
    const verify = await call(p, 'POST', `/factors/${id}/verify`, { token: tok, body: { challenge_id: ch2.json.id, code: totp(secret) } })
    const aal2 = verify.json?.access_token
    const user = await call(p, 'GET', '/user', { token: aal2 || tok })
    const dupFriendly = await call(p, 'POST', '/factors', { token: aal2 || tok, body: { factor_type: 'totp', friendly_name: 'phone' } })
    const unenroll = await call(p, 'DELETE', `/factors/${id}`, { token: aal2 || tok })
    const claims = aal2 ? JSON.parse(Buffer.from(aal2.split('.')[1], 'base64url').toString()) : {}
    const o = Object.fromEntries(Object.entries({ enroll, ch, wrong, ch2, verify, user, dupFriendly, unenroll }).map(([k, v]) => [k, seen(v)]))
    o.aal = claims.aal
    o.amr = (claims.amr || []).map((a) => a.method).sort() // same second: the order is not stable
    return o
  })
  same('mfa flow', out)
  assert.equal(out[1].verify.status, 200)
  assert.equal(out[1].aal, 'aal2')
})

test('admin API: create, list, get, update, generate link, invite, delete, forbidden for anon', async () => {
  const email = `adm-${stamp}@example.com`
  const out = await both(async (p) => {
    const svc = { apikey: p.serviceKey, token: p.serviceKey }
    const create = await call(p, 'POST', '/admin/users', { ...svc, body: { email, password: PW, email_confirm: true, user_metadata: { a: 1 }, app_metadata: { role: 'x' } } })
    const id = create.json.id
    const dup = await call(p, 'POST', '/admin/users', { ...svc, body: { email, password: PW, email_confirm: true } })
    const list = await call(p, 'GET', '/admin/users?page=1&per_page=2', svc)
    const get = await call(p, 'GET', `/admin/users/${id}`, svc)
    const missing = await call(p, 'GET', '/admin/users/00000000-0000-0000-0000-000000000000', svc)
    const upd = await call(p, 'PUT', `/admin/users/${id}`, { ...svc, body: { user_metadata: { a: 2 }, ban_duration: '1h' } })
    const banned = await call(p, 'POST', '/token?grant_type=password', { body: { email, password: PW } })
    const unban = await call(p, 'PUT', `/admin/users/${id}`, { ...svc, body: { ban_duration: 'none' } })
    const link = await call(p, 'POST', '/admin/generate_link', { ...svc, body: { type: 'magiclink', email } })
    const t0 = Date.now() - 1
    const inviteEmail = `inv-${stamp}@example.com`
    const invite = await call(p, 'POST', '/invite', { ...svc, body: { email: inviteEmail } })
    const mail = await mailTo(inviteEmail, t0)
    const forbidden = await call(p, 'GET', '/admin/users', {})
    const si = await call(p, 'POST', '/token?grant_type=password', { body: { email, password: PW } })
    const userAdmin = await call(p, 'GET', '/admin/users', { token: si.json.access_token })
    const signout = await call(p, 'POST', `/admin/users/${id}/factors`, svc)
    const del = await call(p, 'DELETE', `/admin/users/${id}`, svc)
    const gone = await call(p, 'GET', `/admin/users/${id}`, svc)
    const audit = await call(p, 'GET', '/admin/audit?page=1&per_page=1', svc)
    const o = Object.fromEntries(Object.entries({ create, dup, list, get, missing, upd, banned, unban, link, invite, forbidden, userAdmin, signout, del, gone, audit }).map(([k, v]) => [k, seen(v)]))
    o.inviteMail = mailShape(mail)
    o.listTotal = Number(list.headers.includes('x-total-count'))
    return o
  })
  same('admin flow', out)
  assert.equal(out[1].create.status, 200)
  assert.equal(out[1].forbidden.status, 403)
})

test('the same users sign in after a switch of mode, in both directions', async () => {
  const p = P.container
  const email = `sw-${stamp}@example.com`
  const mk = () => call(p, 'POST', '/token?grant_type=password', { body: { email, password: PW } })
  const svc = { apikey: p.serviceKey, token: p.serviceKey }
  assert.equal((await call(p, 'POST', '/admin/users', { ...svc, body: { email, password: PW, email_confirm: true } })).status, 200)
  const si = await mk()
  assert.equal(si.status, 200)
  const refresh = si.json.refresh_token
  const userId = si.json.user.id
  for (const mode of ['builtin', 'container', 'builtin', 'container']) {
    const r = await srv.admin.request('PUT', `/projects/${p.ref}/auth-mode`, { mode })
    assert.equal(r.status, 200, r.text)
    assert.equal(r.json.mode, mode)
    const d = await srv.admin.request('GET', `/projects/${p.ref}`)
    assert.equal(d.json.auth_mode, mode)
    assert.equal(d.json.containers.auth, 'running')
    await sleep(2300) // the gateway caches the project row for 2 s
    const again = await mk()
    assert.equal(again.status, 200, `${mode}: ${again.text}`)
    assert.equal(again.json.user.id, userId, 'same user after the switch')
    const g = await call(p, 'GET', '/user', { token: again.json.access_token })
    assert.equal(g.status, 200)
  }
  // a refresh token from before the switches still works (same tables), and rotates
  const rt = await call(p, 'POST', '/token?grant_type=refresh_token', { body: { refresh_token: refresh } })
  assert.equal(rt.status, 200, rt.text)
  const ok = await srv.admin.request('PUT', `/projects/${p.ref}/auth-mode`, { mode: 'nonsense' })
  assert.equal(ok.status, 400)
})
