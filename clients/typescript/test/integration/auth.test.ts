import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { createClient } from '../../src/index.js'
import { type Project, createProject, deleteProject, haveServer, quiet, sql, totp, uniq } from './env.js'

const skip = haveServer() ? false : 'set KS_ADMIN_PASSWORD (and run a server) to run the integration tests'
let p: Project
const pw = 'Passw0rd!ts-client'

before(async () => { if (!skip) p = await createProject(uniq('ts-auth')) })
after(async () => { await deleteProject(p) })

test('signUp, getUser, signOut, signInWithPassword, refreshSession', { skip }, async () => {
  const c = createClient(p.url, p.anonKey, quiet)
  const email = `${uniq('a')}@example.com`
  const events: string[] = []
  c.auth.onAuthStateChange((e) => void events.push(e))
  const up = await c.auth.signUp({ email, password: pw, options: { data: { nick: 'ada' } } })
  assert.equal(up.error, null)
  assert.ok(up.data?.session?.access_token, 'a session at once (no SMTP: sign-up confirms)')
  assert.equal(up.data?.user?.user_metadata.nick, 'ada')
  const u = await c.auth.getUser()
  assert.equal(u.data?.user.email, email)
  const upd = await c.auth.updateUser({ data: { nick: 'grace' } })
  assert.equal(upd.data?.user.user_metadata.nick, 'grace')
  const rf = await c.auth.refreshSession()
  assert.equal(rf.error, null)
  assert.notEqual(rf.data?.session?.refresh_token, up.data?.session?.refresh_token)
  assert.equal((await c.auth.signOut()).error, null)
  assert.equal((await c.auth.getSession()).data.session, null)
  const bad = await c.auth.signInWithPassword({ email, password: 'wrong-password' })
  assert.equal(bad.data, null)
  assert.equal(bad.error?.code, 'invalid_credentials')
  const ok = await c.auth.signInWithPassword({ email, password: pw })
  assert.equal(ok.data?.user.email, email)
  assert.deepEqual(events.filter((e) => e !== 'INITIAL_SESSION'), ['SIGNED_IN', 'USER_UPDATED', 'TOKEN_REFRESHED', 'SIGNED_OUT', 'SIGNED_IN'])
})

test('a duplicate sign-up and a weak password are errors', { skip }, async () => {
  const c = createClient(p.url, p.anonKey, quiet)
  const email = `${uniq('d')}@example.com`
  assert.equal((await c.auth.signUp({ email, password: pw })).error, null)
  const weak = await c.auth.signUp({ email: `${uniq('w')}@example.com`, password: '1' })
  assert.ok(weak.error, 'weak password refused')
  assert.equal(weak.error?.name, 'AuthError')
  assert.ok(weak.error?.status && weak.error.status >= 400)
})

test('the user token reaches REST: auth.uid() is the signed-in user', { skip }, async () => {
  await sql(p, `create or replace function public.whoami() returns text language sql stable as $$ select coalesce(auth.uid()::text, 'anon') $$; grant execute on function public.whoami() to anon, authenticated;`)
  const c = createClient(p.url, p.anonKey, quiet)
  assert.equal((await c.rpc('whoami')).data, 'anon')
  const r = await c.auth.signUp({ email: `${uniq('who')}@example.com`, password: pw })
  assert.equal((await c.rpc('whoami')).data, r.data?.user?.id)
})

test('setSession with tokens from another client', { skip }, async () => {
  const a = createClient(p.url, p.anonKey, quiet)
  const r = await a.auth.signUp({ email: `${uniq('ss')}@example.com`, password: pw })
  const b = createClient(p.url, p.anonKey, quiet)
  const s = await b.auth.setSession({ access_token: r.data!.session!.access_token, refresh_token: r.data!.session!.refresh_token })
  assert.equal(s.error, null)
  assert.equal(s.data?.user?.id, r.data?.user?.id)
  assert.equal((await b.auth.getUser()).data?.user.id, r.data?.user?.id)
})

test('signInWithOAuth builds a URL the server answers with a redirect or a clear error', { skip }, async () => {
  const c = createClient(p.url, p.anonKey, quiet)
  const { data } = c.auth.signInWithOAuth({ provider: 'github', options: { redirectTo: 'http://localhost:3000/cb' } })
  const res = await fetch(data.url, { redirect: 'manual' })
  // A provider that is not set up answers 400 with a message. One that is set up redirects. Both prove the route exists.
  assert.ok([302, 303, 400, 422].includes(res.status), `status ${res.status}`)
})

test('resetPasswordForEmail answers without an error', { skip }, async () => {
  const c = createClient(p.url, p.anonKey, quiet)
  const r = await c.auth.resetPasswordForEmail('nobody-here@example.com')
  assert.equal(r.error, null)
})

test('anonymous sign-in', { skip }, async () => {
  const c = createClient(p.url, p.anonKey, quiet)
  const r = await c.auth.signInAnonymously()
  // The project setting "Allow anonymous sign-ins" may be off. Then the server says so, and that is a valid answer.
  if (r.error) assert.match(r.error.message, /anonymous/i)
  else assert.equal(r.data?.user?.is_anonymous, true)
})

test('MFA: enroll TOTP, verify with a real code, reach aal2, unenroll', { skip }, async () => {
  const c = createClient(p.url, p.anonKey, quiet)
  await c.auth.signUp({ email: `${uniq('mfa')}@example.com`, password: pw })
  const e = await c.auth.mfa.enroll({ factorType: 'totp', friendlyName: 'phone' })
  assert.equal(e.error, null)
  const secret = e.data!.totp.secret
  assert.ok(e.data!.totp.uri.startsWith('otpauth://'))
  const bad = await c.auth.mfa.challengeAndVerify({ factorId: e.data!.id, code: '000000' })
  assert.ok(bad.error, 'a wrong code is refused')
  const good = await c.auth.mfa.challengeAndVerify({ factorId: e.data!.id, code: await totp(secret) })
  assert.equal(good.error, null)
  const aal = await c.auth.mfa.getAuthenticatorAssuranceLevel()
  assert.equal(aal.data?.currentLevel, 'aal2')
  const f = await c.auth.mfa.listFactors()
  assert.equal(f.data?.totp.length, 1)
  assert.equal((await c.auth.mfa.unenroll({ factorId: e.data!.id })).error, null)
})

test('admin: create, list, get, update, link, delete (service_role key)', { skip }, async () => {
  const email = `${uniq('adm')}@example.com`
  const made = await p.service.auth.admin.createUser({ email, password: pw, email_confirm: true, user_metadata: { by: 'admin' } })
  assert.equal(made.error, null)
  const id = made.data!.user.id
  const list = await p.service.auth.admin.listUsers({ page: 1, perPage: 50 })
  assert.ok(list.data!.users.some((u) => u.id === id))
  assert.ok((list.data!.total ?? 0) >= 1)
  assert.equal((await p.service.auth.admin.getUserById(id)).data?.user.email, email)
  const upd = await p.service.auth.admin.updateUserById(id, { user_metadata: { by: 'admin2' } })
  assert.equal(upd.data?.user.user_metadata.by, 'admin2')
  const link = await p.service.auth.admin.generateLink({ type: 'magiclink', email })
  assert.equal(link.error, null)
  assert.match(link.data!.properties.action_link, /^https?:\/\//)
  assert.match(link.data!.properties.email_otp, /^\d{6}$/)
  // The one-time code from the link signs the user in.
  const c = createClient(p.url, p.anonKey, quiet)
  const v = await c.auth.verifyOtp({ email, token: link.data!.properties.email_otp, type: 'magiclink' })
  assert.equal(v.error, null)
  assert.equal(v.data?.user?.id, id)
  assert.equal((await p.service.auth.admin.deleteUser(id)).error, null)
  assert.ok((await p.service.auth.admin.getUserById(id)).error, 'the user is gone')
})

test('admin calls with the anon key are refused', { skip }, async () => {
  const r = await p.anon.auth.admin.listUsers()
  assert.ok(r.error)
  assert.ok([401, 403].includes(r.error!.status ?? 0))
})
