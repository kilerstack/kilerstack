import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { createClient } from '../../src/index.js'
import { type Project, api, createProject, deleteProject, haveServer, quiet, sleep, sql, uniq } from './env.js'

const skip = haveServer() ? false : 'set KS_ADMIN_PASSWORD (and run a server) to run the integration tests'
let p: Project
let alice: ReturnType<typeof createClient>
let aliceId = ''

before(async () => {
  if (skip) return
  p = await createProject(uniq('ts-rest'))
  await sql(p, `
    create table public.todos (id serial primary key, title text not null, done boolean default false, owner uuid default auth.uid(), tags text[] default '{}', meta jsonb default '{}', n int);
    alter table public.todos enable row level security;
    create policy todos_read on public.todos for select using (true);
    create policy todos_write on public.todos for all to authenticated using (owner = auth.uid()) with check (owner = auth.uid());
    grant select on public.todos to anon; grant all on public.todos to authenticated; grant usage, select on sequence public.todos_id_seq to authenticated;
    create table public.notes (id int primary key, body text, search tsvector generated always as (to_tsvector('english', coalesce(body,''))) stored);
    grant all on public.notes to service_role;
    create table public.kids (id serial primary key, todo_id int references public.todos(id), name text);
    grant all on public.kids to service_role; grant select on public.kids to anon;
    create function public.add(a int, b int) returns int language sql immutable as $$ select a + b $$;
    create function public.todo_titles() returns setof text language sql stable as $$ select title from public.todos order by id $$;
    grant execute on all functions in schema public to anon, authenticated, service_role;
    create schema other; create table other.things (id int primary key, v text);
    grant usage on schema other to service_role; grant all on other.things to service_role;
  `)
  // Expose the second schema through the project's Data API setting, then let PostgREST reload.
  const set = await api('PUT', `/projects/${p.ref}/env/rest`, { set: { PGRST_DB_SCHEMAS: 'public,other' } })
  assert.ok(set.status < 300, `env/rest: ${set.status} ${set.text}`)
  await sleep(4000)
  alice = createClient(p.url, p.anonKey, quiet)
  const r = await alice.auth.signUp({ email: `${uniq('al')}@example.com`, password: 'Passw0rd!ts-client' })
  aliceId = r.data!.user!.id
})
after(async () => { await deleteProject(p) })

test('insert, select with select(), update, delete', { skip }, async () => {
  const ins = await alice.from('todos').insert({ title: 'one' }).select()
  assert.equal(ins.error, null)
  assert.equal(ins.data?.[0].title, 'one')
  assert.equal(ins.data?.[0].owner, aliceId)
  const id = ins.data![0].id
  const bare = await alice.from('todos').insert({ title: 'two' })
  assert.equal(bare.error, null)
  assert.equal(bare.data, null)
  assert.equal(bare.status, 201)
  const upd = await alice.from('todos').update({ done: true }).eq('id', id).select().single()
  assert.equal(upd.data?.done, true)
  const del = await alice.from('todos').delete().eq('id', id).select()
  assert.equal(del.data?.length, 1)
  assert.equal((await alice.from('todos').select().eq('id', id)).data?.length, 0)
})

test('filters, order, limit, range and count against real data', { skip }, async () => {
  const rows = Array.from({ length: 12 }, (_, i) => ({ title: `f-${String(i).padStart(2, '0')}`, n: i, done: i % 2 === 0, tags: i % 3 === 0 ? ['x', 'y'] : ['y'], meta: { k: i } }))
  assert.equal((await alice.from('todos').insert(rows)).error, null)
  const base = () => alice.from('todos').select('title,n').like('title', 'f-%')
  assert.equal((await base().gte('n', 10)).data?.length, 2)
  assert.equal((await base().lt('n', 2)).data?.length, 2)
  assert.deepEqual((await base().in('n', [1, 3, 5]).order('n')).data?.map((r) => r.n), [1, 3, 5])
  assert.deepEqual((await base().order('n', { ascending: false }).limit(3)).data?.map((r) => r.n), [11, 10, 9])
  assert.deepEqual((await base().order('n').range(4, 6)).data?.map((r) => r.n), [4, 5, 6])
  assert.equal((await base().eq('done', true)).data?.length, 6)
  assert.equal((await base().is('n', null)).data?.length, 0)
  assert.equal((await base().not('n', 'in', [0, 1, 2])).data?.length, 9)
  assert.equal((await base().or('n.eq.0,n.eq.11')).data?.length, 2)
  assert.equal((await alice.from('todos').select('title').contains('tags', ['x']).like('title', 'f-%')).data?.length, 4)
  assert.equal((await alice.from('todos').select('title').containedBy('tags', ['x', 'y', 'z']).like('title', 'f-%')).data?.length, 12)
  assert.equal((await alice.from('todos').select('title').overlaps('tags', ['x']).like('title', 'f-%')).data?.length, 4)
  assert.equal((await alice.from('todos').select('title').contains('meta', { k: 5 }).like('title', 'f-%')).data?.length, 1)
  assert.equal((await alice.from('todos').select('title').ilike('title', 'F-0%')).data?.length, 10)
  assert.equal((await alice.from('todos').select('title').match({ done: true, n: 4 })).data?.length, 1)
  const counted = await alice.from('todos').select('*', { count: 'exact' }).like('title', 'f-%').limit(2)
  assert.equal(counted.count, 12)
  assert.equal(counted.data?.length, 2)
  const head = await alice.from('todos').select('*', { count: 'exact', head: true }).like('title', 'f-%')
  assert.equal(head.count, 12)
  assert.equal(head.data, null)
})

test('single, maybeSingle and csv', { skip }, async () => {
  const one = await alice.from('todos').select('title').eq('title', 'f-03').single()
  assert.equal(one.data?.title, 'f-03')
  const none = await alice.from('todos').select('title').eq('title', 'no-such').single()
  assert.equal(none.error?.code, 'PGRST116')
  assert.equal((await alice.from('todos').select('title').eq('title', 'no-such').maybeSingle()).data, null)
  const many = await alice.from('todos').select('title').like('title', 'f-%').maybeSingle()
  assert.equal(many.error?.code, 'PGRST116')
  const csv = await alice.from('todos').select('title,n').eq('title', 'f-05').csv()
  assert.equal(csv.data, 'title,n\nf-05,5')
})

test('upsert with onConflict and ignoreDuplicates', { skip }, async () => {
  assert.equal((await p.service.from('notes').upsert({ id: 1, body: 'first' })).error, null)
  const up = await p.service.from('notes').upsert({ id: 1, body: 'changed' }, { onConflict: 'id' }).select('id,body')
  assert.deepEqual(up.data, [{ id: 1, body: 'changed' }])
  const ig = await p.service.from('notes').upsert({ id: 1, body: 'ignored' }, { ignoreDuplicates: true }).select('id,body')
  assert.deepEqual(ig.data, [])
  assert.equal((await p.service.from('notes').select('body').eq('id', 1).single()).data?.body, 'changed')
})

test('textSearch', { skip }, async () => {
  await p.service.from('notes').upsert([{ id: 2, body: 'the quick brown fox' }, { id: 3, body: 'a lazy dog sleeps' }])
  const r = await p.service.from('notes').select('id').textSearch('search', 'fox', { config: 'english', type: 'plain' })
  assert.deepEqual(r.data, [{ id: 2 }])
  const w = await p.service.from('notes').select('id').textSearch('search', '"lazy dog"', { config: 'english', type: 'websearch' })
  assert.deepEqual(w.data, [{ id: 3 }])
})

test('embedded resources and foreign-table filters', { skip }, async () => {
  const t = await alice.from('todos').insert({ title: 'parent' }).select('id').single()
  await p.service.from('kids').insert([{ todo_id: t.data!.id, name: 'k1' }, { todo_id: t.data!.id, name: 'k2' }])
  const r = await alice.from('todos').select('title, kids(name)').eq('id', t.data!.id).single()
  assert.deepEqual((r.data as any).kids.map((k: any) => k.name).sort(), ['k1', 'k2'])
  const f = await alice.from('todos').select('title, kids(name)').eq('id', t.data!.id).eq('kids.name', 'k1').single()
  assert.equal((f.data as any).kids.length, 1)
})

test('RLS: anon reads, anon cannot write, a user cannot touch another user\'s rows', { skip }, async () => {
  const anon = createClient(p.url, p.anonKey, quiet)
  assert.ok(((await anon.from('todos').select('id').limit(1)).data?.length ?? 0) >= 1)
  const w = await anon.from('todos').insert({ title: 'nope' })
  assert.ok(w.error, 'anon insert is refused')
  assert.ok(['42501', 'PGRST301'].includes(w.error!.code) || /permission|row-level|denied/i.test(w.error!.message))
  const bob = createClient(p.url, p.anonKey, quiet)
  await bob.auth.signUp({ email: `${uniq('bob')}@example.com`, password: 'Passw0rd!ts-client' })
  const mine = await alice.from('todos').insert({ title: 'alice-only' }).select('id').single()
  const upd = await bob.from('todos').update({ title: 'hacked' }).eq('id', mine.data!.id).select()
  assert.deepEqual(upd.data, [])
  assert.equal((await p.service.from('todos').select('title').eq('id', mine.data!.id).single()).data?.title, 'alice-only')
})

test('rpc: POST, GET, filters on a set-returning function, errors', { skip }, async () => {
  assert.equal((await p.anon.rpc('add', { a: 2, b: 3 })).data, 5)
  assert.equal((await p.anon.rpc('add', { a: 4, b: 5 }, { get: true })).data, 9)
  const titles = await p.anon.rpc('todo_titles').limit(2)
  assert.equal(titles.data?.length, 2)
  const bad = await p.anon.rpc('no_such_function')
  assert.ok(bad.error)
  assert.equal(bad.error?.code, 'PGRST202')
})

test('schema(): another schema, and an error for one that is not exposed', { skip }, async () => {
  const ok = await p.service.schema('other').from('things').insert({ id: 1, v: 'x' }).select()
  assert.equal(ok.error, null)
  assert.deepEqual(ok.data, [{ id: 1, v: 'x' }])
  assert.deepEqual((await p.service.schema('other').from('things').select()).data, [{ id: 1, v: 'x' }])
  assert.equal((await p.service.from('things').select()).error?.code, 'PGRST205', 'the default schema has no such table')
  const hidden = await p.service.schema('pg_catalog').from('pg_class').select('relname').limit(1)
  assert.ok(hidden.error, 'a schema that is not exposed is refused')
})

test('errors: unknown table and unknown column', { skip }, async () => {
  const t = await p.anon.from('nope').select()
  assert.equal(t.error?.code, 'PGRST205')
  assert.equal(t.status, 404)
  const c = await p.anon.from('todos').select('nope')
  assert.equal(c.error?.code, '42703')
  await assert.rejects(async () => { await p.anon.from('nope').select().throwOnError() }, (e: Error) => e.name === 'PostgrestError')
})
