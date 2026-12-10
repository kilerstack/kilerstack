import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { FunctionsHttpError, createClient } from '../../src/index.js'
import { BIN, type Project, createProject, deleteProject, deployFunctions, haveServer, quiet, uniq } from './env.js'

const skip = !haveServer() ? 'set KS_ADMIN_PASSWORD (and run a server) to run the integration tests' : !BIN ? 'set KS_BIN to the kilerstack binary to deploy functions' : false
let p: Project

before(async () => {
  if (skip) return
  p = await createProject(uniq('ts-fn'))
  await deployFunctions(p, {
    'hello/index.ts': `Deno.serve(async (req) => {
      const b = await req.json().catch(() => ({}))
      return new Response(JSON.stringify({ message: 'hello ' + (b.name ?? 'world'), method: req.method, auth: !!req.headers.get('authorization') }), { headers: { 'content-type': 'application/json' } })
    })`,
    'text/index.ts': `Deno.serve(() => new Response('plain text', { headers: { 'content-type': 'text/plain' } }))`,
    'bin/index.ts': `Deno.serve(() => new Response(new Uint8Array([1, 2, 3]), { headers: { 'content-type': 'application/octet-stream' } }))`,
    'fail/index.ts': `Deno.serve(() => new Response(JSON.stringify({ error: 'nope' }), { status: 418, headers: { 'content-type': 'application/json' } }))`,
    'echo/index.ts': `Deno.serve(async (req) => new Response(JSON.stringify({ method: req.method, path: new URL(req.url).pathname, ct: req.headers.get('content-type'), body: await req.text() }), { headers: { 'content-type': 'application/json' } }))`,
    'open/index.ts': `Deno.serve(() => new Response('open'))`,
    'whoami/index.ts': `import { createClient } from 'npm:@supabase/supabase-js@2'
      Deno.serve(async (req) => {
        const c = createClient(Deno.env.get('SUPABASE_URL')!, Deno.env.get('SUPABASE_ANON_KEY')!, { global: { headers: { Authorization: req.headers.get('Authorization')! } } })
        const { data } = await c.auth.getUser()
        return new Response(JSON.stringify({ id: data.user?.id ?? null }), { headers: { 'content-type': 'application/json' } })
      })`,
  }, ['--no-verify-jwt', 'open'])
})
after(async () => { await deleteProject(p) })

test('invoke with a JSON body', { skip }, async () => {
  const r = await p.anon.functions.invoke('hello', { body: { name: 'Ada' } })
  assert.equal(r.error, null)
  assert.deepEqual(r.data, { message: 'hello Ada', method: 'POST', auth: true })
})

test('invoke parses text and binary answers', { skip }, async () => {
  assert.equal((await p.anon.functions.invoke('text')).data, 'plain text')
  const bin = await p.anon.functions.invoke<Blob>('bin')
  assert.deepEqual([...new Uint8Array(await bin.data!.arrayBuffer())], [1, 2, 3])
})

test('method, path, string body and custom headers reach the function', { skip }, async () => {
  const r = await p.anon.functions.invoke('echo', { method: 'PUT', path: '/a/b', body: 'raw', headers: { 'content-type': 'text/x-custom' } })
  assert.deepEqual(r.data, { method: 'PUT', path: '/echo/a/b', ct: 'text/x-custom', body: 'raw' })
})

test('a non-2xx answer is a FunctionsHttpError with the Response', { skip }, async () => {
  const r = await p.anon.functions.invoke('fail')
  assert.ok(r.error instanceof FunctionsHttpError)
  assert.equal(r.error?.status, 418)
  assert.deepEqual(await (r.error as FunctionsHttpError).context.json(), { error: 'nope' })
})

test('an unknown function is an error', { skip }, async () => {
  const r = await p.anon.functions.invoke('does-not-exist')
  assert.ok(r.error instanceof FunctionsHttpError)
  assert.equal(r.error?.status, 404)
})

test('verify_jwt: a bad key is refused, --no-verify-jwt functions open', { skip }, async () => {
  const bad = createClient(p.url, 'not.a.jwt', quiet)
  const r = await bad.functions.invoke('hello')
  assert.ok(r.error instanceof FunctionsHttpError)
  assert.equal(r.error?.status, 401)
  const open = await fetch(`${p.url}/functions/v1/open`)
  assert.equal(open.status, 200)
})

test('the signed-in user reaches the function', { skip }, async () => {
  const c = createClient(p.url, p.anonKey, quiet)
  const s = await c.auth.signUp({ email: `${uniq('fn')}@example.com`, password: 'Passw0rd!ts-client' })
  const r = await c.functions.invoke('whoami')
  assert.equal(r.error, null)
  assert.equal((r.data as { id: string }).id, s.data?.user?.id)
})
