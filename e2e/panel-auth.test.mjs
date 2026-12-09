// Authentication module of the panel (W4): users, providers, SMTP and e-mail templates, URL configuration,
// sessions, rate limits, MFA, attack protection, hooks, audit logs and the policy editor. Every action is
// done through the panel routes (same requests the browser sends) and checked against a real GoTrue,
// real Postgres and a real supabase-js client.
//
// Mail tests need a container to reach this machine. The sink listens on 0.0.0.0; the container uses
// host.docker.internal (set SMTP_SINK_HOST for another name).
import http from 'node:http'
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject, psql, authEnvText } from './helpers/server.mjs'
import { startSmtpSink } from './helpers/smtp-sink.mjs'
import { INSTANCE, PREFIX } from './helpers/env.mjs'

let srv, proj, sink, cookie = '', csrf = ''
const A = { email: 'alice-w4@example.com', password: 'Passw0rd!xx' }
const B = { email: 'bob-w4@example.com', password: 'Passw0rd!xx' }
const ids = {}

const html = async (path, init = {}) => {
  const r = await fetch(srv.origin + path, { redirect: 'manual', ...init, headers: { cookie, ...(init.headers || {}) } })
  return { status: r.status, text: await r.text(), headers: r.headers }
}
// body: an object, or a list of [key, value] pairs for repeated fields.
const hx = (path, method = 'GET', body, extra = {}) =>
  html(path, {
    method,
    headers: { 'hx-request': 'true', 'x-csrf-token': csrf, origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded', ...extra },
    body: body ? new URLSearchParams(Array.isArray(body) ? body : Object.entries(body)).toString() : undefined,
  })
const P = (p) => `/projects/${proj.ref}${p}`
const envOf = async () => {
  const r = await srv.admin.request('GET', `/projects/${proj.ref}/env/auth`)
  return Object.fromEntries(r.json.env.map((e) => [e.key, e]))
}
const client = () => createClient(proj.url, proj.anonKey, { auth: { persistSession: false, autoRefreshToken: false } })
const authContainerEnv = () => authEnvText(srv, proj.ref) // container env, or the same settings in builtin mode
const jwtClaims = (t) => JSON.parse(Buffer.from(t.split('.')[1], 'base64url').toString())
const settings = async () => (await fetch(`${proj.url}/auth/v1/settings`, { headers: { apikey: proj.anonKey } })).json()

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, 'panelauth')
  sink = await startSmtpSink()
  const g = await fetch(srv.origin + '/login')
  const lc = g.headers.getSetCookie().map((c) => c.split(';')[0]).join('; ')
  const tok = (await g.text()).match(/name="_login" value="([^"]+)"/)[1]
  const p = await fetch(srv.origin + '/login', {
    method: 'POST', redirect: 'manual',
    headers: { cookie: lc, origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({ _login: tok, password: srv.password, next: '/' }).toString(),
  })
  assert.equal(p.status, 303)
  cookie = p.headers.getSetCookie().map((c) => c.split(';')[0]).filter((c) => c.includes('session')).join('; ')
  csrf = (await (await html('/projects')).text).match(/name="csrf" content="([^"]+)"/)[1]
})

after(async () => {
  if (sink) sink.stop()
  if (proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

test('every Authentication page opens, the sidebar has every entry and the unauthenticated are sent to login', async () => {
  const pages = ['users', 'templates', 'templates?tab=smtp', 'smtp', 'templates/magic-link', 'policies', 'providers', 'sessions', 'rate-limits', 'mfa',
    'url-configuration', 'settings', 'protection', 'hooks', 'audit-logs']
  for (const pg of pages) {
    const r = await html(P(`/auth/${pg}`))
    assert.equal(r.status, 200, pg)
    assert.match(r.text, /<main id="main"/, pg)
  }
  const r = await html(P('/auth/users'))
  const side = r.text.match(/<aside id="sidebar"[\s\S]*?<\/aside>/)[0]
  for (const label of ['Users', 'Emails', 'Policies', 'Sign In / Providers', 'Sessions', 'Rate Limits', 'Multi-Factor', 'URL Configuration', 'Attack Protection', 'Auth Hooks', 'Audit Logs']) {
    assert.ok(side.includes(`<span>${label}</span>`), 'sidebar: ' + label)
  }
  for (const h of ['MANAGE', 'NOTIFICATIONS', 'CONFIGURATION']) assert.match(side.toUpperCase(), new RegExp(h))
  const anon = await fetch(srv.origin + P('/auth/users'), { redirect: 'manual' })
  assert.equal(anon.status, 303)
  const anonPost = await fetch(srv.origin + P('/auth/config/signups'), { method: 'POST', redirect: 'manual', headers: { origin: srv.origin } })
  assert.ok([303, 401, 403].includes(anonPost.status), 'anon POST: ' + anonPost.status)
  const noCsrf = await html(P('/auth/config/signups'), { method: 'POST', headers: { origin: srv.origin } })
  assert.equal(noCsrf.status, 403)
})

test('GoTrue gets the client IP header by default', async () => {
  assert.match(await authContainerEnv(), /^GOTRUE_RATE_LIMIT_HEADER=X-Forwarded-For$/m)
})

test('users: create (auto confirm and not), search by field, sort, columns, detail sheet', async () => {
  const ok = await hx(P('/auth/users'), 'POST', { email: A.email, password: A.password, auto_confirm: '1' })
  assert.equal(ok.status, 204)
  assert.match(ok.headers.get('hx-trigger'), /refreshUsers/)
  const sb = client()
  const login = await sb.auth.signInWithPassword(A)
  assert.ok(login.data.session, JSON.stringify(login.error))
  ids.alice = login.data.user.id
  // not auto confirmed: no sign-in until confirmed
  const raw = await hx(P('/auth/users'), 'POST', [['email', B.email], ['password', B.password], ['auto_confirm', '0']])
  assert.equal(raw.status, 204)
  const nb = await client().auth.signInWithPassword(B)
  assert.ok(nb.error, 'unconfirmed user must not sign in')
  assert.match(nb.error.message, /confirm/i)
  // validation and duplicates answer 422 with the form again
  const bad = await hx(P('/auth/users'), 'POST', { email: 'nope', password: 'x' })
  assert.equal(bad.status, 422)
  assert.match(bad.text, /Enter a valid e-mail address\./)
  const dup = await hx(P('/auth/users'), 'POST', { email: A.email, password: A.password, auto_confirm: '1' })
  assert.equal(dup.status, 422)
  // list
  const list = await html(P('/auth/users'))
  assert.match(list.text, new RegExp(A.email))
  assert.match(list.text, /Total: 2 users/)
  assert.match(list.text, /Unconfirmed/)
  const byId = await html(P(`/auth/users?field=id&q=${ids.alice.slice(0, 8)}`))
  assert.match(byId.text, new RegExp(A.email))
  assert.doesNotMatch(byId.text, new RegExp(B.email))
  const uni = await html(P('/auth/users?field=unified&q=bob-w4'))
  assert.match(uni.text, new RegExp(B.email))
  assert.doesNotMatch(uni.text, new RegExp(A.email))
  const none = await html(P('/auth/users?field=email&q=zzz-nobody'))
  assert.match(none.text, /No users match/)
  const likeEsc = await html(P('/auth/users?field=email&q=%25'))   // "%" is a literal, not a wildcard
  assert.match(likeEsc.text, /No users match/)
  const asc = await html(P('/auth/users?sort=email&dir=asc'))
  assert.ok(asc.text.indexOf(A.email) < asc.text.indexOf(B.email), 'sorted by e-mail ascending')
  const desc = await html(P('/auth/users?sort=email&dir=desc'))
  assert.ok(desc.text.indexOf(A.email) > desc.text.indexOf(B.email))
  const bogus = await html(P('/auth/users?sort=email;drop%20table&dir=sideways'))
  assert.equal(bogus.status, 200)
  // columns: only e-mail, remembered in a cookie
  const only = await fetch(srv.origin + P('/auth/users?cols=email'), { headers: { cookie } })
  const onlyHtml = await only.text()
  assert.doesNotMatch(onlyHtml, /<th scope="col">Display name/)
  assert.match(onlyHtml, />Email</)
  assert.match(only.headers.getSetCookie().join(';'), /gb_auth_cols=email/)
  const remembered = await html(P('/auth/users'), { headers: { cookie: cookie + '; gb_auth_cols=email' } })
  assert.doesNotMatch(remembered.text, /<th scope="col">Phone/)
  // detail sheet
  const sheet = await hx(P(`/auth/users?edit=${ids.alice}`), 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.equal(sheet.status, 200)
  assert.match(sheet.text, /class="sheet/)
  assert.match(sheet.text, new RegExp(A.email))
  assert.match(sheet.text, /Linked identities/)
  assert.match(sheet.text, /Ban user/)
  assert.match(sheet.text, /Send password recovery/)
  const missing = await hx(P('/auth/users?edit=00000000-0000-0000-0000-000000000000'), 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.match(missing.text, /Could not load this user/)
  // the create dialog
  const dlg = await hx(P('/auth/_add?kind=create'), 'GET', undefined, { 'hx-target': 'modal-root' })
  assert.match(dlg.text, /Auto confirm user\?/)
  assert.match(dlg.text, /A confirmation e-mail is not sent/)
  const inv = await hx(P('/auth/_add?kind=invite'), 'GET', undefined, { 'hx-target': 'modal-root' })
  assert.match(inv.text, /Invite user/)
})

test('users: ban, unban, sign out everywhere, recovery needs SMTP', async () => {
  const dlg = await hx(P(`/auth/users/${ids.alice}/_ban`), 'GET', undefined, { 'hx-target': 'modal-root' })
  assert.match(dlg.text, /<dialog/)
  const ban = await hx(P(`/auth/users/${ids.alice}/ban`), 'POST', { duration: '24h' }, { 'hx-current-url': srv.origin + P(`/auth/users?edit=${ids.alice}`) })
  assert.ok(ban.headers.get('hx-redirect'), 'redirects back to the sheet')
  assert.match(ban.headers.get('hx-redirect'), /edit=/)
  const denied = await client().auth.signInWithPassword(A)
  assert.ok(denied.error, 'banned user must not sign in')
  assert.match(denied.error.message, /banned/i)
  const sheet = await hx(P(`/auth/users?edit=${ids.alice}`), 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.match(sheet.text, /Banned until/)
  assert.match(sheet.text, /Unban user/)
  const bad = await hx(P(`/auth/users/${ids.alice}/ban`), 'POST', { duration: 'forever; drop table' })
  assert.equal(bad.status, 422)
  const unban = await hx(P(`/auth/users/${ids.alice}/ban`), 'POST', { duration: 'none' })
  assert.ok(unban.headers.get('hx-redirect'))
  const sb = client()
  const again = await sb.auth.signInWithPassword(A)
  assert.ok(again.data.session, JSON.stringify(again.error))
  const so = await hx(P(`/auth/users/${ids.alice}/signout`), 'POST')
  assert.ok(so.headers.get('hx-redirect'))
  assert.equal(psql(proj.ref, `select count(*) from auth.sessions where user_id = '${ids.alice}'`).trim(), '0')
  const rec = await hx(P(`/auth/users/${ids.alice}/recover`), 'POST', undefined, { 'hx-target': 'ur-form' })
  assert.equal(rec.status, 422)
  assert.match(rec.text, /SMTP is not configured/)
  const invite = await hx(P('/auth/invite'), 'POST', { email: 'invitee-w4@example.com' })
  assert.equal(invite.status, 422)
  assert.match(invite.text, /SMTP is not configured/)
  assert.match(invite.text, /Open SMTP settings/)
})

test('SMTP: the password is never shown, a test mail reaches the server, a bad server reports the step', async () => {
  const dead = await hx(P('/auth/smtp'), 'POST', { enabled: '1', host: '127.0.0.1', port: '1', sender_email: 'no-reply@example.com', user: 'u', password: 'super-secret-pw' })
  assert.equal(dead.status, 200)
  assert.match(dead.text, /Saved/)
  const page = await html(P('/auth/smtp'))
  assert.doesNotMatch(page.text, /super-secret-pw/)
  assert.match(page.text, /stored; leave blank to keep/)
  const env = await envOf()
  assert.equal(env.GOTRUE_SMTP_PASS.secret, true)
  assert.equal(env.GOTRUE_SMTP_PASS.value, '')
  const fail = await hx(P('/auth/smtp/test'), 'POST', { to: 'me@example.com' })
  assert.match(fail.text, /Failed at connect/)
  const notEmail = await hx(P('/auth/smtp/test'), 'POST', { to: 'nope' })
  assert.match(notEmail.text, /Enter a valid e-mail address/)
  const invalid = await hx(P('/auth/smtp'), 'POST', { enabled: '1', host: '', port: '99999', sender_email: 'x', user: 'u' })
  assert.equal(invalid.status, 422)
  assert.match(invalid.text, /Enter the SMTP host/)
  assert.match(invalid.text, /Use a port from 1 to 65535/)
  // the test runs from this machine: use the loopback address
  const ok = await hx(P('/auth/smtp'), 'POST', { enabled: '1', host: '127.0.0.1', port: String(sink.port), sender_email: 'no-reply@example.com', sender_name: 'Panel Auth' })
  assert.match(ok.text, /Saved/)
  const env2 = await envOf()
  assert.equal(env2.GOTRUE_SMTP_USER, undefined, 'user and password are removed with the empty user')
  assert.equal(env2.GOTRUE_SMTP_PASS, undefined)
  const sent = await hx(P('/auth/smtp/test'), 'POST', { to: 'me-w4@example.com' })
  assert.match(sent.text, /Sent in/)
  const mail = await sink.waitFor((m) => m.to.includes('me-w4@example.com'), 10000)
  assert.match(mail.from, /no-reply@example\.com/)
  // now the container must reach the sink
  const real = await hx(P('/auth/smtp'), 'POST', { enabled: '1', host: sink.host, port: String(sink.port), sender_email: 'no-reply@example.com', sender_name: 'Panel Auth' })
  assert.match(real.text, /Saved/)
  assert.match(await authContainerEnv(), new RegExp(`^GOTRUE_SMTP_HOST=${sink.host}$`, 'm'))
})

test('users: invite and password recovery send real mail through auth', async () => {
  const inv = await hx(P('/auth/invite'), 'POST', { email: 'invitee-w4@example.com' })
  assert.equal(inv.status, 204)
  const mail = await sink.waitFor((m) => m.to.includes('invitee-w4@example.com'), 30000)
  assert.match(mail.body, /\/auth\/v1\/verify\?token=/, 'the link goes through the gateway')
  assert.match(mail.body, /type=invite/)
  const row = psql(proj.ref, `select count(*) from auth.users where email = 'invitee-w4@example.com'`).trim()
  assert.equal(row, '1')
  const rec = await hx(P(`/auth/users/${ids.alice}/recover`), 'POST', undefined, { 'hx-target': 'ur-form', 'hx-current-url': srv.origin + P('/auth/users') })
  assert.ok(rec.headers.get('hx-redirect'), rec.text)
  const m2 = await sink.waitFor((m) => m.to.includes(A.email) && /recovery/.test(m.body), 30000)
  assert.match(m2.body, /type=recovery/)
})

test('providers: sign-up switches, Google and Apple panels (secret never shown), Email panel', async () => {
  const page = await html(P('/auth/providers'))
  for (const label of ['Allow new users to sign up', 'Allow manual linking', 'Allow anonymous sign-ins', 'Confirm email', 'Email', 'Apple', 'Google', 'GitHub']) assert.match(page.text, new RegExp(label))
  assert.match(page.text, /ENABLED/)
  // switches: anonymous sign-ins on
  const sw = await hx(P('/auth/config/signups'), 'POST', { signup: '1', linking: '1', anon: '1' })
  assert.equal(sw.status, 200)
  assert.match(sw.text, /Saved\. Auth restarted\./)
  const env = await envOf()
  assert.equal(env.GOTRUE_EXTERNAL_ANONYMOUS_USERS_ENABLED.value, 'true')
  assert.equal(env.GOTRUE_SECURITY_MANUAL_LINKING_ENABLED.value, 'true')
  assert.equal(env.GOTRUE_DISABLE_SIGNUP.value, 'false')
  const anon = await client().auth.signInAnonymously()
  assert.ok(anon.data.session, JSON.stringify(anon.error))
  // sign-ups off
  const off = await hx(P('/auth/config/signups'), 'POST', { linking: '1', anon: '1' })
  assert.match(off.text, /Saved/)
  const blocked = await client().auth.signUp({ email: 'blocked-w4@example.com', password: 'Passw0rd!xx' })
  assert.ok(blocked.error, 'sign-up is off')
  const on = await hx(P('/auth/config/signups'), 'POST', { signup: '1', linking: '1', anon: '1' })
  assert.match(on.text, /Saved/)
  // Google: ids, secret, skip nonce
  const sheet = await hx(P('/auth/providers?edit=google'), 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.match(sheet.text, /Client IDs/)
  assert.match(sheet.text, /Skip nonce checks/)
  assert.match(sheet.text, /\/auth\/v1\/callback/)
  const noSecret = await hx(P('/auth/providers/google'), 'POST', { enabled: '1', client_ids: 'web.apps.example.com', secret: '' }, { 'hx-target': 'prov-form' })
  assert.equal(noSecret.status, 422)
  assert.match(noSecret.text, /Enter the secret/)
  const save = await hx(P('/auth/providers/google'), 'POST', { enabled: '1', client_ids: 'web.apps.example.com, ios.apps.example.com\nweb.apps.example.com', secret: 'google-secret-value', skip_nonce: '1' })
  assert.ok(save.headers.get('hx-redirect'), save.text)
  const st = await settings()
  assert.equal(st.external.google, true)
  const e2 = await envOf()
  assert.equal(e2.GOTRUE_EXTERNAL_GOOGLE_CLIENT_ID.value, 'web.apps.example.com,ios.apps.example.com')
  assert.equal(e2.GOTRUE_EXTERNAL_GOOGLE_SKIP_NONCE_CHECK.value, 'true')
  assert.match(e2.GOTRUE_EXTERNAL_GOOGLE_REDIRECT_URI.value, /\/auth\/v1\/callback$/)
  assert.equal(e2.GOTRUE_EXTERNAL_GOOGLE_SECRET.secret, true)
  const after = await hx(P('/auth/providers?edit=google'), 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.doesNotMatch(after.text, /google-secret-value/)
  assert.match(after.text, /Stored\. Leave blank to keep\./)
  assert.doesNotMatch((await html(P('/auth/providers?edit=google'))).text, /google-secret-value/)
  // saving again without a secret keeps it
  const keep = await hx(P('/auth/providers/google'), 'POST', { enabled: '1', client_ids: 'web.apps.example.com' })
  assert.ok(keep.headers.get('hx-redirect'))
  assert.equal((await envOf()).GOTRUE_EXTERNAL_GOOGLE_SECRET.secret, true)
  // Apple
  const apple = await hx(P('/auth/providers/apple'), 'POST', { enabled: '1', client_ids: 'com.example.app', secret: 'apple-secret-jwt' })
  assert.ok(apple.headers.get('hx-redirect'), apple.text)
  assert.equal((await settings()).external.apple, true)
  assert.match((await hx(P('/auth/providers?edit=apple'), 'GET', undefined, { 'hx-target': 'sheet-root' })).text, /expire every 6 months/)
  // an unknown provider and a bad URL
  assert.equal((await hx(P('/auth/providers/nope'), 'POST', { enabled: '1' })).status, 404)
  const kc = await hx(P('/auth/providers/keycloak'), 'POST', { enabled: '1', client_ids: 'x', secret: 'y', url: 'javascript:alert(1)' }, { 'hx-target': 'prov-form' })
  assert.equal(kc.status, 422)
  assert.match(kc.text, /Enter a full URL/)
  // switch Google off again
  const goff = await hx(P('/auth/providers/google'), 'POST', { client_ids: 'web.apps.example.com' })
  assert.ok(goff.headers.get('hx-redirect'))
  assert.equal((await settings()).external.google, false)
  // Email panel: minimum length and required characters
  const emailSheet = await hx(P('/auth/providers?edit=email'), 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.match(emailSheet.text, /Minimum password length/)
  assert.match(emailSheet.text, /Enable magic links and email OTP/)
  const letters = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ:0123456789'
  const em = await hx(P('/auth/config/provider-email'), 'POST', { _sheet: '1', enabled: '1', secure_change: '1', magic: '1', min_len: '10', required: letters, otp_exp: '3600', otp_len: '6' })
  assert.ok(em.headers.get('hx-redirect'), em.text)
  const weak = await client().auth.signUp({ email: 'weak-w4@example.com', password: 'short1' })
  assert.match(weak.error?.message || '', /at least 10/)
  const weak2 = await client().auth.signUp({ email: 'weak2-w4@example.com', password: 'onlylettersonly' })
  assert.match(weak2.error?.message || '', /each of|character/i)
  const badLen = await hx(P('/auth/config/provider-email'), 'POST', { _sheet: '1', enabled: '1', min_len: '2', required: '' }, { 'hx-target': 'sheet-form' })
  assert.equal(badLen.status, 422)
  assert.match(badLen.text, /Use a whole number from 6 to 128/)
  const noMagic = await hx(P('/auth/config/provider-email'), 'POST', { _sheet: '1', enabled: '1', secure_change: '1', min_len: '8', required: '' })
  assert.ok(noMagic.headers.get('hx-redirect'))
  const otp = await client().auth.signInWithOtp({ email: A.email })
  assert.ok(otp.error, 'magic links are off')
  const back = await hx(P('/auth/config/provider-email'), 'POST', { _sheet: '1', enabled: '1', secure_change: '1', magic: '1', min_len: '6', required: '' })
  assert.ok(back.headers.get('hx-redirect'))
  // Phone (SMS): the list shows it, the sheet takes an SMS provider and its keys; secrets are never shown again
  assert.match((await html(P('/auth/providers'))).text, /Phone \(SMS\)/)
  const phoneSheet = await hx(P('/auth/providers?edit=phone'), 'GET', undefined, { 'hx-target': 'sheet-root' })
  for (const t of ['SMS provider', 'Twilio account SID', 'MessageBird originator', 'SMS OTP length']) assert.match(phoneSheet.text, new RegExp(t))
  const ph = await hx(P('/auth/config/provider-phone'), 'POST', { _sheet: '1', enabled: '1', provider: 'twilio', tw_sid: 'ACe2eFakeSid', tw_token: 'phone-token-secret', tw_msid: 'MGe2eFake', otp_exp: '120', otp_len: '6' })
  assert.ok(ph.headers.get('hx-redirect'), ph.text)
  assert.equal((await settings()).external.phone, true)
  const penv = await envOf()
  assert.equal(penv.GOTRUE_SMS_PROVIDER.value, 'twilio')
  assert.equal(penv.GOTRUE_SMS_TWILIO_AUTH_TOKEN.secret, true)
  assert.doesNotMatch((await html(P('/auth/providers?edit=phone'))).text, /phone-token-secret/)
  const phOff = await hx(P('/auth/config/provider-phone'), 'POST', { _sheet: '1', provider: 'twilio' })
  assert.ok(phOff.headers.get('hx-redirect'))
  assert.equal((await settings()).external.phone, false)
})

test('confirm email needs SMTP; with SMTP it sends the template that was saved in the panel', async () => {
  // SMTP is set at this point, so turning confirmation on works.
  const on = await hx(P('/auth/config/signups'), 'POST', { signup: '1', linking: '1', anon: '1', confirm: '1' })
  assert.match(on.text, /Saved/)
  assert.equal((await envOf()).GOTRUE_MAILER_AUTOCONFIRM.value, 'false')
  // template: bad syntax is refused, a good one is saved and served
  const list = await html(P('/auth/templates'))
  for (const n of ['Confirm sign up', 'Invite user', 'Magic link or OTP', 'Change email address', 'Reset password', 'Reauthentication', 'Password changed', 'MFA method removed']) assert.match(list.text, new RegExp(n))
  const editor = await html(P('/auth/templates/confirm-sign-up'))
  assert.match(editor.text, /Template variables/)
  assert.match(editor.text, /\{\{ \.ConfirmationURL \}\}/)
  assert.match(editor.text, /Source/)
  assert.match(editor.text, /Preview/)
  const bad = await hx(P('/auth/templates/confirm-sign-up'), 'POST', { subject: 'x', body: '<p>{{ .Foo </p>' }, { 'hx-target': 'tpl-status' })
  assert.match(bad.text, /Not saved: Template error/)
  const saved = await hx(P('/auth/templates/confirm-sign-up'), 'POST', { subject: 'Hello from W4', body: '<h1>W4-CUSTOM-MARKER</h1><a href="{{ .ConfirmationURL }}">go</a>' }, { 'hx-target': 'tpl-status' })
  assert.match(saved.text, /Saved\. Auth restarted\./)
  const served = await fetch(`${proj.url}/_tpl/confirm-sign-up`)
  assert.equal(served.status, 200, 'GoTrue fetches this URL without an apikey')
  assert.match(await served.text(), /W4-CUSTOM-MARKER/)
  assert.equal((await fetch(`${proj.url}/_tpl/magic-link`)).status, 404)
  assert.equal((await fetch(`${proj.url}/_tpl/../../etc/passwd`)).status === 200, false)
  const env = await envOf()
  assert.match(env.GOTRUE_MAILER_TEMPLATES_CONFIRMATION.value, /\/p\/[a-z0-9]+\/_tpl\/confirm-sign-up\?v=\d+$/)
  assert.equal(env.GOTRUE_MAILER_SUBJECTS_CONFIRMATION.value, 'Hello from W4')
  // preview of the editor text (a draft) is its own sandboxed page
  const draft = await hx(P('/auth/templates/confirm-sign-up/draft'), 'POST', { subject: 'S {{ .Email }}', body: '<p style="color:red">PREVIEW-{{ .Token }}</p>' })
  const src = draft.text.match(/src="([^"]+)"/)[1].replaceAll('&amp;', '&')
  const prev = await html(src)
  assert.equal(prev.status, 200)
  assert.match(prev.text, /PREVIEW-123456/)
  assert.match(prev.text, /person@example\.com/)
  assert.match(prev.headers.get('content-security-policy'), /sandbox/)
  assert.match(prev.headers.get('content-security-policy'), /default-src 'none'/)
  // sign up: the mail carries the custom subject and body
  const su = await client().auth.signUp({ email: 'mailed-w4@example.com', password: 'Passw0rd!xx' })
  assert.ifError(su.error)
  const mail = await sink.waitFor((m) => m.to.includes('mailed-w4@example.com'), 40000)
  assert.match(mail.raw, /Subject: Hello from W4/)
  assert.match(mail.body, /W4-CUSTOM-MARKER/)
  assert.match(mail.body, /\/auth\/v1\/verify\?token=/)
  // reset goes back to the built-in text
  const dlg = await hx(P('/auth/templates/confirm-sign-up/_reset'), 'GET', undefined, { 'hx-target': 'modal-root' })
  assert.match(dlg.text, /Reset this template/)
  const reset = await hx(P('/auth/templates/confirm-sign-up/reset'), 'POST')
  assert.ok(reset.headers.get('hx-redirect'))
  assert.equal((await fetch(`${proj.url}/_tpl/confirm-sign-up`)).status, 404)
  assert.equal((await envOf()).GOTRUE_MAILER_TEMPLATES_CONFIRMATION, undefined)
  // security notifications are plain switches
  const nt = await hx(P('/auth/config/notifications'), 'POST', { pw: '1', mfa_add: '1' })
  assert.match(nt.text, /Saved/)
  assert.equal((await envOf()).GOTRUE_MAILER_NOTIFICATIONS_PASSWORD_CHANGED_ENABLED.value, 'true')
  // confirm email off again so later sign-ups work without mail
  const offc = await hx(P('/auth/config/signups'), 'POST', { signup: '1', linking: '1', anon: '1' })
  assert.match(offc.text, /Saved/)
})

test('URL configuration: site URL and the redirect list decide where mail links go', async () => {
  const bad = await hx(P('/auth/config/site-url'), 'POST', { site_url: 'ftp://x' })
  assert.equal(bad.status, 422)
  assert.match(bad.text, /Enter a full URL/)
  const empty = await hx(P('/auth/config/site-url'), 'POST', { site_url: '' })
  assert.equal(empty.status, 422)
  const ok = await hx(P('/auth/config/site-url'), 'POST', { site_url: 'https://app.example.com/' })
  assert.match(ok.text, /Saved/)
  assert.equal((await envOf()).GOTRUE_SITE_URL.value, 'https://app.example.com')
  assert.match((await html(P('/auth/settings'))).text, /https:\/\/app\.example\.com/)
  // before: a redirect that is not listed falls back to the site URL (one fresh user per mail: auth allows one mail per user and minute)
  for (const e of ['redir1-w4@example.com', 'redir2-w4@example.com']) {
    assert.equal((await srv.admin.request('POST', `/projects/${proj.ref}/auth/users`, { email: e, password: 'Passw0rd!xx' })).status, 201)
  }
  await client().auth.resetPasswordForEmail('redir1-w4@example.com', { redirectTo: 'myapp://callback' })
  const m1 = await sink.waitFor((m) => m.to.includes('redir1-w4@example.com'), 30000)
  assert.match(m1.body, /redirect_to=/)
  assert.doesNotMatch(m1.body, /myapp/)
  const nu = await hx(P('/auth/redirect-urls/add'), 'POST', { url: 'not a url' }, { 'hx-target': 'redirect-form' })
  assert.equal(nu.status, 422)
  const add = await hx(P('/auth/redirect-urls/add'), 'POST', { url: 'myapp://callback' })
  assert.ok(add.headers.get('hx-redirect'))
  const dup = await hx(P('/auth/redirect-urls/add'), 'POST', { url: 'myapp://callback' }, { 'hx-target': 'redirect-form' })
  assert.equal(dup.status, 422)
  assert.match(dup.text, /already in the list/)
  await hx(P('/auth/redirect-urls/add'), 'POST', { url: 'https://*.example.com/**' })
  assert.equal((await envOf()).GOTRUE_URI_ALLOW_LIST.value, 'myapp://callback,https://*.example.com/**')
  const page = await html(P('/auth/url-configuration'))
  assert.match(page.text, /Total URLs: 2/)
  // after: the listed redirect survives in the mail link
  await client().auth.resetPasswordForEmail('redir2-w4@example.com', { redirectTo: 'myapp://callback' })
  const m2 = await sink.waitFor((m) => m.to.includes('redir2-w4@example.com'), 30000)
  assert.match(m2.body, /redirect_to=myapp/)
  const del = await hx(P('/auth/redirect-urls/delete'), 'POST', [['url', 'myapp://callback']])
  assert.ok(del.headers.get('hx-redirect'))
  assert.equal((await envOf()).GOTRUE_URI_ALLOW_LIST.value, 'https://*.example.com/**')
  const delAll = await hx(P('/auth/redirect-urls/delete'), 'POST', [['url', 'https://*.example.com/**']])
  assert.ok(delAll.headers.get('hx-redirect'))
  assert.equal((await envOf()).GOTRUE_URI_ALLOW_LIST, undefined)
})

test('sessions, rate limits (and the IP header), multi-factor, attack protection, audit logs', async () => {
  // access token lifetime
  const bad = await hx(P('/auth/config/sessions-access'), 'POST', { jwt_exp: '10' })
  assert.equal(bad.status, 422)
  assert.match(bad.text, /Use a whole number from 300 to 604800/)
  const ok = await hx(P('/auth/config/sessions-access'), 'POST', { jwt_exp: '900' })
  assert.match(ok.text, /Saved/)
  const li = await client().auth.signInWithPassword(A)
  assert.equal(li.data.session.expires_in, 900)
  const tb = await hx(P('/auth/config/sessions-user'), 'POST', { single: '1', timebox: '24', inactivity: '2' })
  assert.match(tb.text, /Saved/)
  const env = await envOf()
  assert.equal(env.GOTRUE_SESSIONS_SINGLE_PER_USER.value, 'true')
  assert.equal(env.GOTRUE_SESSIONS_TIMEBOX.value, '24h')
  assert.equal(env.GOTRUE_SESSIONS_INACTIVITY_TIMEOUT.value, '2h')
  assert.match((await html(P('/auth/sessions'))).text, /value="24"/)
  const rf = await hx(P('/auth/config/sessions-refresh'), 'POST', { rotation: '1', reuse: '30' })
  assert.match(rf.text, /Saved/)
  assert.equal((await envOf()).GOTRUE_SECURITY_REFRESH_TOKEN_REUSE_INTERVAL.value, '30')
  // put sessions back
  await hx(P('/auth/config/sessions-user'), 'POST', { timebox: '', inactivity: '' })
  await hx(P('/auth/config/sessions-access'), 'POST', { jwt_exp: '3600' })
  // rate limits
  const rlBad = await hx(P('/auth/config/rate-limits'), 'POST', { refresh: '0', email: 'many' })
  assert.equal(rlBad.status, 422)
  const rl = await hx(P('/auth/config/rate-limits'), 'POST', { refresh: '200', email: '40', freq: '30', anon: '77' })
  assert.match(rl.text, /Saved/)
  assert.match(rl.text, /2400 requests per hour/)
  const e2 = await envOf()
  assert.equal(e2.GOTRUE_RATE_LIMIT_TOKEN_REFRESH.value, '200')
  assert.equal(e2.GOTRUE_RATE_LIMIT_EMAIL_SENT.value, '40')
  assert.equal(e2.GOTRUE_SMTP_MAX_FREQUENCY.value, '30s')
  assert.equal(e2.GOTRUE_RATE_LIMIT_ANONYMOUS_USERS.value, '77')
  const rpage = await html(P('/auth/rate-limits'))
  assert.match(rpage.text, /value="200"/)
  assert.match(rpage.text, /X-Forwarded-For/)
  // IP forwarding: off removes the header from the container, on brings it back
  const ipOff = await hx(P('/auth/config/rate-ip'), 'POST', {})
  assert.match(ipOff.text, /Saved/)
  assert.doesNotMatch(await authContainerEnv(), /^GOTRUE_RATE_LIMIT_HEADER=/m)
  const ipOn = await hx(P('/auth/config/rate-ip'), 'POST', { fwd: '1' })
  assert.match(ipOn.text, /Saved/)
  assert.match(await authContainerEnv(), /^GOTRUE_RATE_LIMIT_HEADER=X-Forwarded-For$/m)
  // multi-factor
  const mfa = await hx(P('/auth/config/mfa'), 'POST', { totp: 'false', max: '5' })
  assert.match(mfa.text, /Saved/)
  const e3 = await envOf()
  assert.equal(e3.GOTRUE_MFA_TOTP_ENROLL_ENABLED.value, 'false')
  assert.equal(e3.GOTRUE_MFA_TOTP_VERIFY_ENABLED.value, 'false')
  assert.equal(e3.GOTRUE_MFA_MAX_ENROLLED_FACTORS.value, '5')
  const sbm = client()
  await sbm.auth.signInWithPassword(A)
  const enroll = await sbm.auth.mfa.enroll({ factorType: 'totp' })
  assert.ok(enroll.error, 'TOTP is off')
  await hx(P('/auth/config/mfa'), 'POST', { totp: 'true', max: '10' })
  const enroll2 = await sbm.auth.mfa.enroll({ factorType: 'totp' })
  assert.ifError(enroll2.error)
  // attack protection
  const noSecret = await hx(P('/auth/config/captcha'), 'POST', { captcha: '1', provider: 'hcaptcha', secret: '' })
  assert.equal(noSecret.status, 422)
  assert.match(noSecret.text, /Enter the captcha secret/)
  const cap = await hx(P('/auth/config/captcha'), 'POST', { captcha: '1', provider: 'turnstile', secret: 'captcha-secret-value', hibp: '' })
  assert.match(cap.text, /Saved/)
  assert.doesNotMatch(cap.text, /captcha-secret-value/)
  assert.doesNotMatch((await html(P('/auth/protection'))).text, /captcha-secret-value/)
  assert.equal((await envOf()).GOTRUE_SECURITY_CAPTCHA_SECRET.secret, true)
  const blocked = await client().auth.signInWithPassword(A)
  assert.ok(blocked.error, 'captcha is required')
  assert.match(blocked.error.message, /captcha/i)
  const capOff = await hx(P('/auth/config/captcha'), 'POST', { provider: 'turnstile', hibp: '1' })
  assert.match(capOff.text, /Saved/)
  assert.ok((await client().auth.signInWithPassword(A)).data.session)
  assert.equal((await envOf()).GOTRUE_PASSWORD_HIBP_ENABLED.value, 'true')
  await hx(P('/auth/config/captcha'), 'POST', { provider: 'turnstile' })
  // audit logs
  const au = await html(P('/auth/audit-logs'))
  assert.match(au.text, /Write audit logs to the database/)
  assert.match(au.text, /Latest entries/)
  assert.match(au.text, /user_signedup|login/)
  const auOff = await hx(P('/auth/config/audit'), 'POST', {})
  assert.match(auOff.text, /Saved/)
  assert.equal((await envOf()).GOTRUE_AUDIT_LOG_DISABLE_POSTGRES.value, 'true')
  await hx(P('/auth/config/audit'), 'POST', { audit: '1' })
  assert.equal((await envOf()).GOTRUE_AUDIT_LOG_DISABLE_POSTGRES.value, 'false')
  // unknown card
  assert.equal((await hx(P('/auth/config/nope'), 'POST', {})).status, 404)
})

test('auth hooks: a Postgres function adds a claim; HTTPS hooks need a URL and keep their secret', async () => {
  psql(proj.ref, `
    create or replace function public.w4_claims(event jsonb) returns jsonb language plpgsql as $$
    begin
      event := jsonb_set(event, '{claims,w4}', '"yes"');
      return event;
    end $$;
    grant usage on schema public to supabase_auth_admin;
    grant execute on function public.w4_claims(jsonb) to supabase_auth_admin;`)
  const page = await html(P('/auth/hooks?edit=custom-access-token'))
  assert.match(page.text, /w4_claims/)
  for (const t of ['Customize Access Token', 'Before User Created', 'Send Email', 'Send SMS']) assert.match(page.text, new RegExp(t))
  const bad = await hx(P('/auth/hooks/custom-access-token'), 'POST', { enabled: '1', kind: 'pg', schema: 'public', function: 'x; drop' }, { 'hx-target': 'hook-form' })
  assert.equal(bad.status, 422)
  const save = await hx(P('/auth/hooks/custom-access-token'), 'POST', { enabled: '1', kind: 'pg', schema: 'public', function: 'w4_claims' })
  assert.ok(save.headers.get('hx-redirect'), save.text)
  assert.equal((await envOf()).GOTRUE_HOOK_CUSTOM_ACCESS_TOKEN_URI.value, 'pg-functions://postgres/public/w4_claims')
  const login = await client().auth.signInWithPassword(A)
  assert.ifError(login.error)
  assert.equal(jwtClaims(login.data.session.access_token).w4, 'yes')
  // HTTPS
  const badSecret = await hx(P('/auth/hooks/before-user-created'), 'POST', { enabled: '1', kind: 'https', url: 'https://hooks.example.com/auth', secret: 'plain-secret' }, { 'hx-target': 'hook-form' })
  assert.equal(badSecret.status, 422)
  assert.match(badSecret.text, /v1,whsec_/)
  const noUrl = await hx(P('/auth/hooks/before-user-created'), 'POST', { enabled: '1', kind: 'https', url: 'nope', secret: '' }, { 'hx-target': 'hook-form' })
  assert.equal(noUrl.status, 422)
  assert.match(noUrl.text, /Enter the full URL/)
  const gen = await hx(P('/auth/hooks/_secret'), 'POST')
  const secret = gen.text.match(/value="(v1,whsec_[^"]+)"/)[1].replaceAll('&#43;', '+').replaceAll('&#61;', '=').replaceAll('&#34;', '"').replaceAll('&amp;', '&')
  const https = await hx(P('/auth/hooks/before-user-created'), 'POST', { enabled: '', kind: 'https', url: 'https://hooks.example.com/auth', secret })
  assert.ok(https.headers.get('hx-redirect'), https.text)
  assert.equal((await envOf()).GOTRUE_HOOK_BEFORE_USER_CREATED_SECRETS.secret, true)
  const shown = await html(P('/auth/hooks?edit=before-user-created'))
  assert.doesNotMatch(shown.text, new RegExp(secret.replace(/[+/]/g, '.')))
  // switch the claim hook off again
  const off = await hx(P('/auth/hooks/custom-access-token'), 'POST', { kind: 'pg', schema: 'public', function: 'w4_claims' })
  assert.ok(off.headers.get('hx-redirect'))
  const login2 = await client().auth.signInWithPassword(A)
  assert.equal(jwtClaims(login2.data.session.access_token).w4, undefined)
})

test('policy editor: create, preview, edit, delete, RLS switch, templates, and refusal of SQL that is not one expression', async () => {
  psql(proj.ref, `create table public.notes(id serial primary key, owner uuid not null default auth.uid(), body text);
    grant select, insert, update, delete on public.notes to anon, authenticated;
    grant usage, select on sequence public.notes_id_seq to anon, authenticated;`)
  const before = await html(P('/auth/policies'))
  assert.match(before.text, /notes/)
  assert.match(before.text, /RLS off/)
  assert.match(before.text, /Create policy/)
  assert.match(before.text, /Automatically enable Row Level Security/)
  const sheet = await hx(P('/auth/policies?new=notes'), 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.equal(sheet.status, 200)
  assert.match(sheet.text, /Create a new Row Level Security policy/)
  for (const f of ['Policy name', 'Policy behavior', 'Policy command', 'Target roles', 'USING expression', 'WITH CHECK expression', 'SQL preview', 'Save policy']) assert.match(sheet.text, new RegExp(f))
  assert.match(sheet.text, /Enable users to view their own data only/)
  // RLS on
  const rls = await hx(P('/policies/rls'), 'POST', { schema: 'public', table: 'notes', enabled: 'true' })
  assert.ok(rls.headers.get('hx-redirect'))
  assert.equal(psql(proj.ref, `select relrowsecurity from pg_class where oid = 'public.notes'::regclass`).trim(), 't')
  // live preview
  const pre = await hx(P('/policies/preview'), 'POST', [['schema', 'public'], ['table', 'notes'], ['name', 'owner reads'], ['command', 'SELECT'], ['roles', 'authenticated'], ['using', '(select auth.uid()) = owner']])
  assert.equal(pre.status, 200)
  assert.match(pre.text, /<span class="sq-kw">create<\/span> <span class="sq-kw">policy<\/span>/)
  assert.match(pre.text, /owner reads/)
  assert.match(pre.text, /authenticated/)
  const preBad = await hx(P('/policies/preview'), 'POST', [['schema', 'public'], ['table', 'notes'], ['name', 'x'], ['command', 'SELECT'], ['using', 'true; drop table public.notes']])
  assert.match(preBad.text, /Remove the semicolon/)
  const xss = await hx(P('/policies/preview'), 'POST', [['schema', 'public'], ['table', 'notes'], ['name', '<img src=x onerror=alert(1)>'], ['command', 'SELECT'], ['using', "'<script>'"]])
  assert.doesNotMatch(xss.text, /<img|<script>/)
  // create two policies
  const c1 = await hx(P('/policies/save'), 'POST', [['schema', 'public'], ['table', 'notes'], ['target', 'table'], ['name', 'owner reads'], ['behavior', 'permissive'], ['command', 'SELECT'], ['roles', 'authenticated'], ['using', '(select auth.uid()) = owner']], { 'hx-current-url': srv.origin + P('/auth/policies?schema=public&new=notes') })
  assert.ok(c1.headers.get('hx-redirect'), c1.text)
  assert.doesNotMatch(c1.headers.get('hx-redirect'), /new=/, 'returns to the list without the sheet')
  const c2 = await hx(P('/policies/save'), 'POST', [['schema', 'public'], ['table', 'notes'], ['target', 'table'], ['name', 'owner writes'], ['command', 'INSERT'], ['roles', 'authenticated'], ['check', '(select auth.uid()) = owner']])
  assert.ok(c2.headers.get('hx-redirect'), c2.text)
  const pol = psql(proj.ref, `select policyname || '|' || cmd || '|' || roles::text from pg_policies where tablename = 'notes' order by 1`)
  assert.match(pol, /owner reads\|SELECT\|\{authenticated\}/)
  assert.match(pol, /owner writes\|INSERT\|\{authenticated\}/)
  // RLS decides what supabase-js sees
  const sa = client()
  const sb = client()
  assert.ok((await sa.auth.signInWithPassword(A)).data.session)
  await client().auth.signUp({ email: B.email, password: B.password })
  psql(proj.ref, `update auth.users set email_confirmed_at = now() where email = '${B.email}'`)
  assert.ok((await sb.auth.signInWithPassword(B)).data.session)
  const ins = await sa.from('notes').insert({ body: 'alice note' })
  assert.ifError(ins.error)
  const insB = await sb.from('notes').insert({ owner: (await sa.auth.getUser()).data.user.id, body: 'forged' })
  assert.ok(insB.error, 'WITH CHECK refuses a row for someone else')
  assert.equal((await sa.from('notes').select('body')).data.length, 1)
  assert.equal((await sb.from('notes').select('body')).data.length, 0, 'bob sees nothing')
  assert.equal((await client().from('notes').select('body')).data.length, 0, 'anon sees nothing')
  // duplicate name: the database refuses and the form shows why
  const dup = await hx(P('/policies/save'), 'POST', [['schema', 'public'], ['table', 'notes'], ['target', 'table'], ['name', 'owner reads'], ['command', 'SELECT'], ['using', 'true']], { 'hx-target': 'policy-form' })
  assert.equal(dup.status, 422)
  assert.match(dup.text, /already exists/)
  // edit: rename and widen to everybody
  const editSheet = await hx(P('/auth/policies?edit=' + encodeURIComponent('notes~owner reads')), 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.match(editSheet.text, /Edit Row Level Security policy/)
  assert.match(editSheet.text, /auth\.uid\(\)/)
  assert.match(editSheet.text, /name="original" value="owner reads"/)
  const ed = await hx(P('/policies/save'), 'POST', [['schema', 'public'], ['table', 'notes'], ['target', 'table'], ['original', 'owner reads'], ['name', 'everyone reads'], ['command', 'SELECT'], ['using', 'true']])
  assert.ok(ed.headers.get('hx-redirect'), ed.text)
  const names = psql(proj.ref, `select string_agg(policyname, ',' order by policyname) from pg_policies where tablename = 'notes'`).trim()
  assert.equal(names, 'everyone reads,owner writes')
  assert.equal((await sb.from('notes').select('body')).data.length, 1, 'bob sees the row now')
  // injection and bad input
  const inj = await hx(P('/policies/save'), 'POST', [['schema', 'public'], ['table', 'notes'], ['target', 'table'], ['name', 'evil'], ['command', 'SELECT'], ['using', 'true); drop table public.notes; --']], { 'hx-target': 'policy-form' })
  assert.equal(inj.status, 422)
  const inj2 = await hx(P('/policies/save'), 'POST', [['schema', 'public'], ['table', 'notes'], ['target', 'table'], ['name', 'x" on public.notes; drop table public.notes; --'], ['command', 'SELECT'], ['using', 'true']], { 'hx-target': 'policy-form' })
  assert.equal(inj2.status, 422)
  const inj3 = await hx(P('/policies/save'), 'POST', [['schema', 'public'], ['table', 'notes"; drop table public.notes; --'], ['target', 'table'], ['name', 'n'], ['command', 'SELECT'], ['using', 'true']], { 'hx-target': 'policy-form' })
  assert.equal(inj3.status, 422)
  const inj4 = await hx(P('/policies/save'), 'POST', [['schema', 'public'], ['table', 'notes'], ['target', 'table'], ['name', 'r'], ['command', 'SELECT'], ['roles', 'authenticated; drop table public.notes'], ['using', 'true']], { 'hx-target': 'policy-form' })
  assert.equal(inj4.status, 422)
  assert.equal(psql(proj.ref, `select count(*) from pg_class where relname = 'notes'`).trim(), '1', 'the table is still there')
  // templates fill the form
  const tpl = await hx(P('/policies/_form?template=own-update&schema=public&table=notes&target=table&name='), 'GET', undefined, { 'hx-target': 'policy-form' })
  assert.match(tpl.text, /value="UPDATE" checked/)
  assert.match(tpl.text, /\(select auth\.uid\(\)\) = user_id/)
  const stor = await hx(P('/policies/_form?template=bucket-own-folder&schema=storage&table=objects&target=storage'), 'GET', undefined, { 'hx-target': 'policy-form' })
  assert.match(stor.text, /storage\.foldername\(name\)/)
  assert.match(stor.text, /value="storage\.objects"|storage\.objects/)
  const rt = await hx(P('/policies/_form?template=rt-broadcast-receive&schema=realtime&table=messages&target=realtime'), 'GET', undefined, { 'hx-target': 'policy-form' })
  assert.match(rt.text, /realtime\.messages\.extension in \(&#39;broadcast&#39;\)|realtime\.messages\.extension in/)
  // storage and realtime targets save through the same route
  const sp = await hx(P('/policies/save'), 'POST', [['schema', 'storage'], ['table', 'objects'], ['target', 'storage'], ['name', 'w4 public read'], ['command', 'SELECT'], ['using', "bucket_id = 'public-files'"]])
  assert.ok(sp.headers.get('hx-redirect'), sp.text)
  const rp = await hx(P('/policies/save'), 'POST', [['schema', 'realtime'], ['table', 'messages'], ['target', 'realtime'], ['name', 'w4 receive'], ['command', 'SELECT'], ['roles', 'authenticated'], ['using', "realtime.messages.extension in ('broadcast')"]])
  assert.ok(rp.headers.get('hx-redirect'), rp.text)
  assert.equal(psql(proj.ref, `select count(*) from pg_policies where policyname in ('w4 public read', 'w4 receive')`).trim(), '2')
  const other = await html(P('/auth/policies?schema=storage'))
  assert.match(other.text, /w4 public read/)
  // filter
  const filtered = await html(P('/auth/policies?q=everyone'))
  assert.match(filtered.text, /everyone reads/)
  assert.doesNotMatch(filtered.text, /owner writes/)
  // delete asks first, then deletes
  const dd = await hx(P('/policies/_delete?schema=public&table=notes&name=owner%20writes'), 'GET', undefined, { 'hx-target': 'modal-root' })
  assert.match(dd.text, /Delete policy &#34;owner writes&#34;\?|Delete policy "owner writes"\?/)
  const del = await hx(P('/policies/delete'), 'POST', { schema: 'public', table: 'notes', name: 'owner writes' })
  assert.ok(del.headers.get('hx-redirect'))
  assert.equal(psql(proj.ref, `select count(*) from pg_policies where policyname = 'owner writes'`).trim(), '0')
  // RLS off asks first
  const off = await hx(P('/policies/_rls?schema=public&table=notes'), 'GET', undefined, { 'hx-target': 'modal-root' })
  assert.match(off.text, /Disable row level security/)
  await hx(P('/policies/rls'), 'POST', { schema: 'public', table: 'notes', enabled: 'false' })
  assert.equal(psql(proj.ref, `select relrowsecurity from pg_class where oid = 'public.notes'::regclass`).trim(), 'f')
  // the automatic RLS trigger
  const trig = await hx(P('/policies/auto-rls'), 'POST', { enabled: 'true' })
  assert.ok(trig.headers.get('hx-redirect'), trig.text)
  psql(proj.ref, 'create table public.auto_rls_probe(id int)')
  assert.equal(psql(proj.ref, `select relrowsecurity from pg_class where oid = 'public.auto_rls_probe'::regclass`).trim(), 't')
  assert.match((await html(P('/auth/policies'))).text, /The trigger is active/)
  await hx(P('/policies/auto-rls'), 'POST', { enabled: 'false' })
  psql(proj.ref, 'create table public.auto_rls_probe2(id int)')
  assert.equal(psql(proj.ref, `select relrowsecurity from pg_class where oid = 'public.auto_rls_probe2'::regclass`).trim(), 'f')
})

test('users: delete asks for the e-mail, then removes the user and their sessions', async () => {
  const dlg = await hx(P(`/auth/users/${ids.alice}/_delete`), 'GET', undefined, { 'hx-target': 'modal-root' })
  assert.match(dlg.text, new RegExp(A.email))
  assert.match(dlg.text, /data-confirm/)
  const wrong = await hx(P(`/auth/users/${ids.alice}/delete`), 'POST', { confirm: 'someone else' })
  assert.equal(wrong.status, 422)
  assert.match(wrong.text, /does not match/)
  assert.equal(psql(proj.ref, `select count(*) from auth.users where id = '${ids.alice}'`).trim(), '1')
  const del = await hx(P(`/auth/users/${ids.alice}/delete`), 'POST', { confirm: A.email })
  assert.ok(del.headers.get('hx-redirect'), del.text)
  assert.equal(psql(proj.ref, `select count(*) from auth.users where id = '${ids.alice}'`).trim(), '0')
  assert.ok((await client().auth.signInWithPassword(A)).error)
  const gone = await hx(P(`/auth/users?edit=${ids.alice}`), 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.match(gone.text, /Could not load this user/)
})

test('project hosts never reach the template route of another project, and the page escapes user data', async () => {
  const other = await fetch(`${srv.origin}/p/nosuchproject/_tpl/confirm-sign-up`)
  assert.equal(other.status, 404)
  // a user whose name holds markup is escaped in the list and in the sheet
  const evil = '<img src=x onerror=alert(1)>@example.com'
  psql(proj.ref, `insert into auth.users(id, instance_id, aud, role, email, raw_user_meta_data, created_at, updated_at, email_confirmed_at)
    values (gen_random_uuid(), '00000000-0000-0000-0000-000000000000', 'authenticated', 'authenticated', $q$${evil}$q$, '{"full_name": "<script>alert(1)</script>"}', now(), now(), now())`)
  const list = await html(P('/auth/users?field=unified&q=img'))
  assert.doesNotMatch(list.text, /<img src=x/)
  assert.doesNotMatch(list.text, /<script>alert/)
  assert.match(list.text, /&lt;img src=x/)
})
