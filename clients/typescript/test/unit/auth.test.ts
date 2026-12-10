import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createClient, MemoryStorage } from '../../src/index.js'
import type { AuthChangeEvent } from '../../src/index.js'
import { KEY, URL_, jwt, mockFetch, sessionBody, sleep } from './mock.js'

const opts = (fetch: any, extra: Record<string, unknown> = {}) => ({ fetch, auth: { autoRefreshToken: false, ...extra } })

test('signUp sends apikey, saves the session and returns it', async () => {
  const { fetch, calls } = mockFetch(() => ({ json: sessionBody() }))
  const c = createClient(URL_, KEY, opts(fetch))
  const r = await c.auth.signUp({ email: 'a@b.c', password: 'secret-pass', options: { data: { name: 'A' } } })
  assert.equal(r.error, null)
  assert.equal(r.data?.user?.id, 'u1')
  assert.equal(calls[0]!.url, `${URL_}/auth/v1/signup`)
  assert.equal(calls[0]!.headers.apikey, KEY)
  assert.equal(calls[0]!.headers.authorization, `Bearer ${KEY}`)
  assert.deepEqual(calls[0]!.body.data, { name: 'A' })
  assert.equal(calls[0]!.body.email, 'a@b.c')
  assert.equal((await c.auth.getSession()).data.session?.user.email, 'a@b.c')
})

test('signUp that needs a confirmation returns the user and no session', async () => {
  const { fetch } = mockFetch(() => ({ json: { id: 'u2', aud: 'authenticated', email: 'x@y.z', app_metadata: {}, user_metadata: {}, created_at: 'now' } }))
  const c = createClient(URL_, KEY, opts(fetch))
  const r = await c.auth.signUp({ email: 'x@y.z', password: 'pw-pw-pw-pw' })
  assert.equal(r.error, null)
  assert.equal(r.data?.session, null)
  assert.equal(r.data?.user?.id, 'u2')
  assert.equal((await c.auth.getSession()).data.session, null)
})

test('signUp needs an email or a phone', async () => {
  const { fetch, calls } = mockFetch(() => ({ json: {} }))
  const r = await createClient(URL_, KEY, opts(fetch)).auth.signUp({ password: 'x' })
  assert.equal(r.error?.code, 'validation_failed')
  assert.equal(calls.length, 0)
})

test('signInWithPassword maps a GoTrue error to AuthError', async () => {
  const { fetch, calls } = mockFetch(() => ({ status: 400, json: { code: 400, error_code: 'invalid_credentials', msg: 'Invalid login credentials' } }))
  const c = createClient(URL_, KEY, opts(fetch))
  const r = await c.auth.signInWithPassword({ email: 'a@b.c', password: 'bad' })
  assert.equal(r.data, null)
  assert.equal(r.error?.message, 'Invalid login credentials')
  assert.equal(r.error?.code, 'invalid_credentials')
  assert.equal(r.error?.status, 400)
  assert.equal(r.error?.name, 'AuthError')
  assert.match(calls[0]!.url, /\/auth\/v1\/token\?grant_type=password$/)
})

test('a network failure becomes an AuthError, not an exception', async () => {
  const c = createClient(URL_, KEY, opts(async () => { throw new TypeError('fetch failed') }))
  const r = await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  assert.match(r.error?.message ?? '', /fetch failed/)
  assert.equal(r.error?.code, 'unexpected_failure')
})

test('the session is stored and a second client restores it', async () => {
  const storage = new MemoryStorage()
  const a = mockFetch(() => ({ json: sessionBody() }))
  await createClient(URL_, KEY, opts(a.fetch, { storage })).auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  assert.ok(storage.getItem('kilerstack.auth.token'))
  const b = mockFetch(() => ({ json: {} }))
  const c2 = createClient(URL_, KEY, opts(b.fetch, { storage }))
  assert.equal((await c2.auth.getSession()).data.session?.refresh_token, 'refresh-1')
  assert.equal(b.calls.length, 0)
})

test('persistSession false keeps nothing in storage', async () => {
  const storage = new MemoryStorage()
  const { fetch } = mockFetch(() => ({ json: sessionBody() }))
  const c = createClient(URL_, KEY, opts(fetch, { storage, persistSession: false }))
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  assert.equal(storage.getItem('kilerstack.auth.token'), null)
  assert.ok((await c.auth.getSession()).data.session)
})

test('a broken stored value counts as no session', async () => {
  const storage = new MemoryStorage()
  storage.setItem('kilerstack.auth.token', '{not json')
  const { fetch } = mockFetch(() => ({ json: {} }))
  assert.equal((await createClient(URL_, KEY, opts(fetch, { storage })).auth.getSession()).data.session, null)
})

test('getSession refreshes an expired access token', async () => {
  const expired = sessionBody({ expires_at: Math.floor(Date.now() / 1000) - 5, expires_in: 3600 })
  const storage = new MemoryStorage()
  storage.setItem('kilerstack.auth.token', JSON.stringify(expired))
  const fresh = sessionBody({ refresh_token: 'refresh-2' })
  const { fetch, calls } = mockFetch(() => ({ json: fresh }))
  const c = createClient(URL_, KEY, opts(fetch, { storage }))
  const events: AuthChangeEvent[] = []
  c.auth.onAuthStateChange((e) => void events.push(e))
  const r = await c.auth.getSession()
  assert.equal(r.data.session?.refresh_token, 'refresh-2')
  assert.match(calls[0]!.url, /grant_type=refresh_token/)
  assert.deepEqual(calls[0]!.body, { refresh_token: 'refresh-1' })
  assert.ok(events.includes('TOKEN_REFRESHED'))
})

test('two refreshes at once send one request', async () => {
  const { fetch, calls } = mockFetch(async () => { await sleep(20); return { json: sessionBody({ refresh_token: 'r2' }) } })
  const c = createClient(URL_, KEY, opts(fetch))
  await c.auth.setSession({ access_token: sessionBody().access_token, refresh_token: 'r1' }).catch(() => {})
  calls.length = 0
  const storage = new MemoryStorage()
  storage.setItem('kilerstack.auth.token', JSON.stringify(sessionBody()))
  const c2 = createClient(URL_, KEY, opts(fetch, { storage }))
  const [a, b] = await Promise.all([c2.auth.refreshSession(), c2.auth.refreshSession()])
  assert.equal(calls.length, 1)
  assert.equal(a.data?.session?.refresh_token, 'r2')
  assert.equal(b.data?.session?.refresh_token, 'r2')
})

test('a refresh the server refuses ends the session', async () => {
  const storage = new MemoryStorage()
  storage.setItem('kilerstack.auth.token', JSON.stringify(sessionBody()))
  const { fetch } = mockFetch(() => ({ status: 400, json: { error_code: 'refresh_token_not_found', msg: 'Invalid Refresh Token: Refresh Token Not Found' } }))
  const c = createClient(URL_, KEY, opts(fetch, { storage }))
  const events: AuthChangeEvent[] = []
  c.auth.onAuthStateChange((e) => void events.push(e))
  const r = await c.auth.refreshSession()
  assert.equal(r.error?.code, 'refresh_token_not_found')
  assert.equal((await c.auth.getSession()).data.session, null)
  assert.equal(storage.getItem('kilerstack.auth.token'), null)
  assert.ok(events.includes('SIGNED_OUT'))
})

test('a refresh that fails on the network keeps the session', async () => {
  const storage = new MemoryStorage()
  storage.setItem('kilerstack.auth.token', JSON.stringify(sessionBody()))
  const c = createClient(URL_, KEY, opts(async () => { throw new Error('offline') }, { storage }))
  const r = await c.auth.refreshSession()
  assert.ok(r.error)
  assert.ok(storage.getItem('kilerstack.auth.token'))
})

test('autoRefreshToken refreshes before the token expires', async () => {
  const short = sessionBody({ expires_in: 2, expires_at: Math.floor(Date.now() / 1000) + 2 })
  const { fetch, calls } = mockFetch((c) => (c.url.includes('grant_type=refresh_token') ? { json: sessionBody({ refresh_token: 'auto' }) } : { json: short }))
  const c = createClient(URL_, KEY, { fetch, auth: { autoRefreshToken: true } })
  const seen: string[] = []
  c.auth.onAuthStateChange((e) => void seen.push(e))
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  await sleep(1500)
  assert.ok(calls.some((x) => x.url.includes('grant_type=refresh_token')), 'a refresh call')
  assert.ok(seen.includes('TOKEN_REFRESHED'))
  assert.equal((await c.auth.getSession()).data.session?.refresh_token, 'auto')
  c.auth.stopAutoRefresh()
})

test('stopAutoRefresh clears the timer', async () => {
  const short = sessionBody({ expires_in: 2, expires_at: Math.floor(Date.now() / 1000) + 2 })
  const { fetch, calls } = mockFetch(() => ({ json: short }))
  const c = createClient(URL_, KEY, { fetch, auth: { autoRefreshToken: true } })
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  c.auth.stopAutoRefresh()
  await sleep(1300)
  assert.equal(calls.length, 1)
})

test('events: SIGNED_IN, USER_UPDATED, SIGNED_OUT and INITIAL_SESSION', async () => {
  const { fetch } = mockFetch((c) => {
    if (c.url.endsWith('/user')) return { json: { ...sessionBody().user, user_metadata: { n: 1 } } }
    if (c.url.includes('/logout')) return { status: 204 }
    return { json: sessionBody() }
  })
  const c = createClient(URL_, KEY, opts(fetch))
  const seen: string[] = []
  const sub = c.auth.onAuthStateChange((e) => void seen.push(e))
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  await c.auth.updateUser({ data: { n: 1 } })
  await c.auth.signOut()
  assert.deepEqual(seen, ['INITIAL_SESSION', 'SIGNED_IN', 'USER_UPDATED', 'SIGNED_OUT'])
  sub.data.subscription.unsubscribe()
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  assert.equal(seen.length, 4)
})

test('signOut calls /logout with the user token and clears the session; a 401 is not an error', async () => {
  const { fetch, calls } = mockFetch((c) => (c.url.includes('/logout') ? { status: 401, json: { msg: 'bad jwt' } } : { json: sessionBody() }))
  const c = createClient(URL_, KEY, opts(fetch))
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  const r = await c.auth.signOut({ scope: 'global' })
  assert.equal(r.error, null)
  const lo = calls.find((x) => x.url.includes('/logout'))!
  assert.match(lo.url, /scope=global/)
  assert.match(lo.headers.authorization!, /^Bearer eyJ/)
  assert.equal((await c.auth.getSession()).data.session, null)
})

test('signOut with scope local does not call the server', async () => {
  const { fetch, calls } = mockFetch(() => ({ json: sessionBody() }))
  const c = createClient(URL_, KEY, opts(fetch))
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  await c.auth.signOut({ scope: 'local' })
  assert.equal(calls.length, 1)
})

test('signInWithOtp, verifyOtp and resend', async () => {
  const { fetch, calls } = mockFetch((c) => (c.url.endsWith('/verify') ? { json: sessionBody() } : { json: {} }))
  const c = createClient(URL_, KEY, opts(fetch))
  const o = await c.auth.signInWithOtp({ email: 'a@b.c', options: { emailRedirectTo: 'myapp://cb', shouldCreateUser: false } })
  assert.equal(o.error, null)
  assert.match(calls[0]!.url, /\/otp\?redirect_to=myapp%3A%2F%2Fcb$/)
  assert.equal(calls[0]!.body.create_user, false)
  const v = await c.auth.verifyOtp({ email: 'a@b.c', token: '123456', type: 'email' })
  assert.equal(v.data?.session?.refresh_token, 'refresh-1')
  assert.deepEqual(calls[1]!.body, { email: 'a@b.c', token: '123456', type: 'email' })
  await c.auth.resend({ type: 'signup', email: 'a@b.c' })
  assert.match(calls[2]!.url, /\/resend$/)
})

test('signInWithOAuth builds the authorize URL', () => {
  const c = createClient(URL_, KEY, opts(async () => new Response('{}')))
  const r = c.auth.signInWithOAuth({ provider: 'google', options: { redirectTo: 'myapp://cb', scopes: 'email profile', queryParams: { prompt: 'consent' } } })
  const u = new URL(r.data.url)
  assert.equal(u.origin + u.pathname, 'http://kilerstack.test/p/abc123/auth/v1/authorize')
  assert.equal(u.searchParams.get('provider'), 'google')
  assert.equal(u.searchParams.get('redirect_to'), 'myapp://cb')
  assert.equal(u.searchParams.get('scopes'), 'email profile')
  assert.equal(u.searchParams.get('prompt'), 'consent')
})

test('setSessionFromUrl reads the fragment and loads the user', async () => {
  const s = sessionBody()
  const { fetch, calls } = mockFetch(() => ({ json: s.user }))
  const c = createClient(URL_, KEY, opts(fetch))
  const r = await c.auth.setSessionFromUrl(`myapp://cb#access_token=${s.access_token}&refresh_token=rr&token_type=bearer`)
  assert.equal(r.error, null)
  assert.equal(r.data?.session.refresh_token, 'rr')
  assert.equal(calls[0]!.headers.authorization, `Bearer ${s.access_token}`)
  const bad = await c.auth.setSessionFromUrl('myapp://cb#error=access_denied&error_description=Nope')
  assert.equal(bad.error?.message, 'Nope')
  const none = await c.auth.setSessionFromUrl('myapp://cb')
  assert.equal(none.error?.code, 'no_session_in_url')
})

test('setSession with an expired access token refreshes', async () => {
  const expired = jwt({ exp: Math.floor(Date.now() / 1000) - 100 })
  const { fetch, calls } = mockFetch(() => ({ json: sessionBody() }))
  const r = await createClient(URL_, KEY, opts(fetch)).auth.setSession({ access_token: expired, refresh_token: 'old' })
  assert.equal(r.error, null)
  assert.match(calls[0]!.url, /grant_type=refresh_token/)
})

test('getUser, updateUser and resetPasswordForEmail', async () => {
  const { fetch, calls } = mockFetch((c) => (c.url.endsWith('/recover') || c.url.includes('/recover?') ? { json: {} } : { json: sessionBody().user }))
  const c = createClient(URL_, KEY, opts(fetch))
  assert.equal((await c.auth.getUser()).error?.code, 'session_not_found')
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' }).catch(() => {})
  const u = await c.auth.getUser(sessionBody().access_token)
  assert.equal(u.data?.user.id, 'u1')
  await c.auth.resetPasswordForEmail('a@b.c', { redirectTo: 'https://app/reset' })
  const rec = calls.find((x) => x.url.includes('/recover'))!
  assert.match(rec.url, /redirect_to=https%3A%2F%2Fapp%2Freset/)
  assert.equal(rec.body.email, 'a@b.c')
})

test('signInAnonymously posts no email', async () => {
  const { fetch, calls } = mockFetch(() => ({ json: sessionBody({ user: { ...sessionBody().user, is_anonymous: true } }) }))
  const r = await createClient(URL_, KEY, opts(fetch)).auth.signInAnonymously({ data: { guest: true } })
  assert.equal(r.data?.user?.is_anonymous, true)
  assert.equal(calls[0]!.body.email, undefined)
  assert.deepEqual(calls[0]!.body.data, { guest: true })
})

test('MFA: enroll, challenge, verify, unenroll, listFactors', async () => {
  const { fetch, calls } = mockFetch((c) => {
    if (c.url.endsWith('/factors')) return { json: { id: 'f1', type: 'totp', totp: { qr_code: '<svg/>', secret: 'S', uri: 'otpauth://x' } } }
    if (c.url.endsWith('/challenge')) return { json: { id: 'ch1', expires_at: 1 } }
    if (c.url.endsWith('/verify')) return { json: sessionBody({ refresh_token: 'aal2' }) }
    if (c.url.endsWith('/user')) return { json: { ...sessionBody().user, factors: [{ id: 'f1', factor_type: 'totp', status: 'verified' }, { id: 'f2', factor_type: 'totp', status: 'unverified' }] } }
    if (c.method === 'DELETE') return { json: { id: 'f1' } }
    return { json: sessionBody() }
  })
  const c = createClient(URL_, KEY, opts(fetch))
  assert.equal((await c.auth.mfa.enroll()).error?.code, 'session_not_found')
  await c.auth.signInWithPassword({ email: 'a@b.c', password: 'x' })
  const e = await c.auth.mfa.enroll({ friendlyName: 'phone', issuer: 'App' })
  assert.equal(e.data?.totp.secret, 'S')
  const v = await c.auth.mfa.challengeAndVerify({ factorId: 'f1', code: '123456' })
  assert.equal(v.error, null)
  assert.deepEqual(calls.find((x) => x.url.endsWith('/verify'))!.body, { challenge_id: 'ch1', code: '123456' })
  const l = await c.auth.mfa.listFactors()
  assert.equal(l.data?.all.length, 2)
  assert.equal(l.data?.totp.length, 1)
  assert.equal((await c.auth.mfa.unenroll({ factorId: 'f1' })).data?.id, 'f1')
})

test('admin: listUsers, createUser, deleteUser, generateLink use the service key', async () => {
  const { fetch, calls } = mockFetch((c) => {
    if (c.url.includes('/admin/users') && c.method === 'GET') return { json: { users: [{ id: 'u1' }], aud: 'authenticated' }, headers: { 'x-total-count': '7' } }
    if (c.url.endsWith('/admin/generate_link')) return { json: { action_link: 'http://x/verify?token=1', email_otp: '123456', hashed_token: 'h', redirect_to: 'http://app', verification_type: 'magiclink', id: 'u1', email: 'a@b.c' } }
    if (c.method === 'DELETE') return { json: {} }
    return { json: { id: 'u9', email: 'n@b.c' } }
  })
  const c = createClient(URL_, 'service-key', opts(fetch))
  const l = await c.auth.admin.listUsers({ page: 2, perPage: 10 })
  assert.equal(l.data?.total, 7)
  assert.match(calls[0]!.url, /\/admin\/users\?page=2&per_page=10$/)
  assert.equal(calls[0]!.headers.authorization, 'Bearer service-key')
  const u = await c.auth.admin.createUser({ email: 'n@b.c', password: 'pw', email_confirm: true })
  assert.equal(u.data?.user.id, 'u9')
  assert.equal(calls[1]!.body.email_confirm, true)
  const g = await c.auth.admin.generateLink({ type: 'magiclink', email: 'a@b.c', options: { redirectTo: 'http://app' } })
  assert.equal(g.data?.properties.email_otp, '123456')
  assert.equal(g.data?.user.id, 'u1')
  assert.equal(calls[2]!.body.redirect_to, 'http://app')
  const d = await c.auth.admin.deleteUser('u1')
  assert.equal(d.error, null)
  assert.match(calls[3]!.url, /\/admin\/users\/u1$/)
})

test('admin errors come back as AuthError', async () => {
  const { fetch } = mockFetch(() => ({ status: 403, json: { msg: 'User not allowed', error_code: 'not_admin' } }))
  const r = await createClient(URL_, KEY, opts(fetch)).auth.admin.listUsers()
  assert.equal(r.error?.code, 'not_admin')
})
