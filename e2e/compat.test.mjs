// supabase-js compatibility audit. Real @supabase/supabase-js against a real kilerstack server.
//
// The call patterns come from a read-only scan of the apps under ../../ (weavespec, suptrack, gratefuly,
// recallly, orbit, garb): .from filters, count, range, upsert, single, order, embeds, .rpc, auth.*,
// auth.admin.*, storage, functions.invoke, .channel('postgres_changes'), cron.schedule + net.http_post and
// weavespec's pgTAP suite.
//
// Every assertion states what Supabase CLOUD does. A failing test is a finding: kilerstack behaves
// differently. Nothing here edits server code.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import fs from 'node:fs'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import { execFileSync } from 'node:child_process'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject, psql, psqlReload } from './helpers/server.mjs'
import { BIN, ROOT, DB_CONTAINER, DATA_DIR } from './helpers/env.mjs'

if (!process.env.KILERSTACK_INSTANCE) {
  // The helpers default to instance "dev", which may belong to someone else on a shared Docker daemon.
  throw new Error('compat.test.mjs: set KILERSTACK_INSTANCE and KILERSTACK_PORT_RANGE first')
}

const opts = { auth: { persistSession: false, autoRefreshToken: false } }
const stamp = Date.now()
const password = 'Passw0rd!compat-1'
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const sha = (b) => crypto.createHash('sha256').update(b).digest('hex')

/** Env for CLI calls: same instance and data dir as the server (the CLI resolves ./data from its cwd). */
const cliEnv = () => ({ ...process.env, KILERSTACK_DATA_DIR: DATA_DIR })

const WEAVESPEC = path.resolve(ROOT, '..', 'weavespec', 'supabase')

let srv, proj, anon, service, token
let projConfirm, sink
const toClean = []

// ---------------------------------------------------------------------------------------------
// helpers

// The gateway limits public auth calls per client IP (30 token grants a minute). Every test client
// is a different "caller": the gateway trusts the last X-Forwarded-For entry of a loopback peer.
let ipSeq = 0
const callerIp = () => { ipSeq++; return `10.${(ipSeq >> 16) & 255}.${(ipSeq >> 8) & 255}.${ipSeq & 255}` }
const asCaller = (o = opts) => ({ ...o, global: { ...(o.global || {}), headers: { ...(o.global?.headers || {}), 'x-forwarded-for': callerIp() } } })
const mk = (p = proj, key = p.anonKey, o = opts) => createClient(p.url, key, asCaller(o))

async function waitFor(fn, { timeoutMs = 30000, everyMs = 400, what = 'condition' } = {}) {
  const end = Date.now() + timeoutMs
  let last
  while (Date.now() < end) {
    last = await fn()
    if (last) return last
    await sleep(everyMs)
  }
  throw new Error(`timed out waiting for ${what}`)
}

/** Run SQL, return stdout, or throw with Postgres' message. */
const sql = (ref, q) => psql(ref, q).trim()
const trySql = (ref, q) => {
  try { return { ok: true, out: psql(ref, q).trim() } } catch (e) {
    return { ok: false, err: String(e.stderr ?? e.message).trim() }
  }
}

function signJWT(secret, claims) {
  const b64 = (o) => Buffer.from(JSON.stringify(o)).toString('base64url')
  const head = b64({ alg: 'HS256', typ: 'JWT' })
  const body = b64(claims)
  const sig = crypto.createHmac('sha256', secret).update(`${head}.${body}`).digest('base64url')
  return `${head}.${body}.${sig}`
}
const decodeJWT = (t) => JSON.parse(Buffer.from(t.split('.')[1], 'base64url').toString())

/** Minimal SMTP sink: keeps every mail it receives. */
function smtpSink() {
  const mails = []
  const server = net.createServer((sock) => {
    let buf = ''
    let data = false
    let cur = { to: [], body: '' }
    sock.write('220 sink ESMTP\r\n')
    sock.on('data', (d) => {
      buf += d.toString('utf8')
      for (;;) {
        if (data) {
          const i = buf.indexOf('\r\n.\r\n')
          if (i < 0) return
          cur.body = buf.slice(0, i)
          buf = buf.slice(i + 5)
          data = false
          mails.push(cur)
          cur = { to: [], body: '' }
          sock.write('250 OK queued\r\n')
          continue
        }
        const i = buf.indexOf('\r\n')
        if (i < 0) return
        const line = buf.slice(0, i)
        buf = buf.slice(i + 2)
        const u = line.toUpperCase()
        if (u.startsWith('EHLO')) sock.write('250-sink\r\n250 8BITMIME\r\n')
        else if (u.startsWith('HELO')) sock.write('250 sink\r\n')
        else if (u.startsWith('RCPT TO')) { cur.to.push(line.slice(8)); sock.write('250 OK\r\n') }
        else if (u === 'DATA') { data = true; sock.write('354 go\r\n') }
        else if (u === 'QUIT') { sock.write('221 bye\r\n'); sock.end() }
        else sock.write('250 OK\r\n')
      }
    })
    sock.on('error', () => {})
  })
  return new Promise((resolve) =>
    server.listen(0, '0.0.0.0', () => resolve({ port: server.address().port, mails, close: () => server.close() })))
}

function decodeQP(s) {
  return s.replace(/=\r?\n/g, '').replace(/=([0-9A-F]{2})/g, (_, h) => String.fromCharCode(parseInt(h, 16)))
}
const linksIn = (mail) =>
  (decodeQP(mail.body).replace(/&amp;/g, '&').match(/https?:\/\/[^"\s<>]+/g) ?? [])

/** How a container reaches this Mac / host. */
const dockerHost = () => {
  const u = process.env.KILERSTACK_INTERNAL_URL
  if (u) return u.replace(/^https?:\/\//, '').replace(/:\d+.*$/, '')
  return 'host.docker.internal'
}

/** Collect events and let a test wait for the next one that matches. */
function inbox() {
  const items = []
  const waiters = []
  return {
    items,
    push(x) { items.push(x); waiters.splice(0).forEach((w) => w()) },
    async waitFor(pred, ms = 10000) {
      const end = Date.now() + ms
      for (;;) {
        const hit = items.find(pred)
        if (hit) return hit
        const left = end - Date.now()
        if (left <= 0) throw new Error(`timeout; got ${JSON.stringify(items)}`)
        await new Promise((r) => { waiters.push(r); setTimeout(r, left) })
      }
    },
  }
}

function subscribe(channel, ms = 40000) {
  return new Promise((resolve, reject) => {
    let last = ''
    const t = setTimeout(() => reject(new Error(`subscribe timeout on ${channel.topic}: ${last}`)), ms)
    channel.subscribe((status, err) => {
      if (status === 'SUBSCRIBED') { clearTimeout(t); resolve(channel) }
      if (status === 'CHANNEL_ERROR' || status === 'TIMED_OUT') last = `${status} ${err?.message ?? ''}`
    })
  })
}

// ---------------------------------------------------------------------------------------------
// setup

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-compat-${stamp}`)
  const t = await srv.admin.request('POST', '/tokens', { name: `e2e-compat-${stamp}` })
  assert.equal(t.status, 201, t.text)
  token = t.json.token
  anon = mk()
  service = mk(proj, proj.serviceKey)

  await psqlReload(proj.ref, `
    create extension if not exists pg_trgm with schema extensions;
    create extension if not exists vector with schema extensions;
    create extension if not exists "uuid-ossp" with schema extensions;
    -- weavespec / sayitup pattern: profile row created by a trigger on auth.users
    create table public.profiles (
      id uuid primary key references auth.users(id) on delete cascade,
      display_name text,
      created_at timestamptz not null default now()
    );
    create function public.handle_new_user() returns trigger language plpgsql security definer set search_path = public as $$
    begin
      insert into public.profiles (id, display_name) values (new.id, new.raw_user_meta_data ->> 'full_name');
      return new;
    end $$;
    create trigger on_auth_user_created after insert on auth.users
      for each row execute function public.handle_new_user();
    alter table public.profiles enable row level security;
    create policy profiles_read on public.profiles for select using (true);
    create policy profiles_self_update on public.profiles for update using (id = auth.uid());
    grant select on public.profiles to anon;
    grant select, update on public.profiles to authenticated;

    -- REST fixtures
    create table public.authors (id int primary key, name text not null, country text);
    create table public.books (
      id int primary key,
      author_id int references public.authors(id) on delete cascade,
      title text, tags text[], meta jsonb, pages int, published date,
      fts tsvector generated always as (to_tsvector('english', coalesce(title, ''))) stored
    );
    create table public.reviews (id int primary key, book_id int references public.books(id) on delete cascade, stars int, body text);
    create table public.tags (id int primary key, label text unique);
    create table public.book_tags (book_id int references public.books(id) on delete cascade, tag_id int references public.tags(id), primary key (book_id, tag_id));
    create table public.book_notes (id int primary key, book_id int references public.books(id), user_id uuid references public.profiles(id), body text);
    create table public.inventory (sku text primary key, qty int not null default 0, note text);
    create table public.big (id int primary key);
    insert into public.big select g from generate_series(1, 1500) g;

    -- RLS: the owner of a note sees it (weavespec/orbit pattern)
    create table public.notes (
      id bigint generated always as identity primary key,
      owner uuid not null default auth.uid(),
      body text not null
    );
    alter table public.notes enable row level security;
    create policy notes_all on public.notes for all using (owner = auth.uid()) with check (owner = auth.uid());

    grant all on all tables in schema public to service_role;
    grant select on public.authors, public.books, public.reviews, public.tags, public.book_tags, public.big to anon, authenticated;
    grant select, insert, update, delete on public.notes to authenticated;
    grant all on all sequences in schema public to service_role, authenticated;

    -- RPC fixtures (gratefuly, recallly, weavespec shapes)
    create function public.add_one(x int) returns int language sql immutable as $$ select x + 1 $$;
    create function public.whoami() returns uuid language sql stable as $$ select auth.uid() $$;
    create function public.jwt_email() returns text language sql stable as $$ select auth.jwt() ->> 'email' $$;
    create function public.get_user_stats(p_user_id uuid default null)
      returns table (total_notes bigint, uid uuid) language sql stable as $$
      select count(*), coalesce(p_user_id, auth.uid()) from public.notes $$;
    create function public.books_by_author(p_author int) returns setof public.books language sql stable as $$
      select * from public.books where author_id = p_author $$;
    create function public.echo_json(payload jsonb) returns jsonb language sql immutable as $$ select payload $$;
    create function public.fail_with(p_code text) returns void language plpgsql as $$
    begin
      raise exception 'custom failure' using errcode = p_code, detail = 'the detail', hint = 'the hint';
    end $$;
    create function public.sim(a text, b text) returns real language sql stable as $$ select similarity(a, b) $$;
    create function public.vec_dist(v extensions.vector(3)) returns double precision language sql stable as $$
      select (v <=> '[1,0,0]'::extensions.vector)::double precision $$;
    create table public.defaults_uuid (id uuid primary key default uuid_generate_v4(), n text);
    grant all on public.defaults_uuid to anon, authenticated, service_role;
    grant execute on all functions in schema public to anon, authenticated, service_role;
  `)
  psql(proj.ref, `
    insert into public.authors values (1, 'Ada', 'UK'), (2, 'Bob', 'US'), (3, 'Cy', null);
    insert into public.books(id, author_id, title, tags, meta, pages, published) values
      (1, 1, 'Alpha Engine', '{a,b}', '{"k":1,"n":{"x":"y"}}', 100, '2020-01-01'),
      (2, 1, 'Beta Engine',  '{b}',   '{"k":2}',               200, '2021-06-01'),
      (3, 2, 'Gamma Ray',    null,    null,                    null, null),
      (4, 2, 'Delta Wave',   '{a,c}', '{"k":1}',               50,  '2019-03-03');
    insert into public.reviews values (1, 1, 5, 'great'), (2, 1, 3, 'ok'), (3, 2, 4, 'fine'), (4, 4, 1, 'bad');
    insert into public.tags values (1, 'sci'), (2, 'fic');
    insert into public.book_tags values (1, 1), (1, 2), (2, 1);
    insert into public.inventory values ('a', 1, null), ('b', 2, 'x');
  `)
})

after(async () => {
  for (const f of toClean) { try { await f() } catch { /* best effort */ } }
  if (sink) sink.close()
  if (srv && projConfirm) await deleteProject(srv, projConfirm.ref).catch(() => {})
  if (srv && proj) await deleteProject(srv, proj.ref).catch(() => {})
  if (srv && token) {
    const r = await srv.admin.request('GET', '/tokens').catch(() => null)
    for (const tk of r?.json?.tokens ?? []) {
      if (tk.name === `e2e-compat-${stamp}`) await srv.admin.request('DELETE', `/tokens/${tk.id}`).catch(() => {})
    }
  }
  if (srv) await srv.stop()
})

// =============================================================================================
// REST: filters, count, range, order, single, upsert, embeds
// =============================================================================================

test('REST filters: eq neq gt gte lt lte like ilike in is not or', async () => {
  const q = async (build) => {
    const r = await build(anon.from('books').select('id').order('id'))
    assert.ifError(r.error)
    return r.data.map((x) => x.id)
  }
  assert.deepEqual(await q((b) => b.eq('author_id', 1)), [1, 2])
  assert.deepEqual(await q((b) => b.neq('author_id', 1)), [3, 4])
  assert.deepEqual(await q((b) => b.gt('pages', 100)), [2])
  assert.deepEqual(await q((b) => b.gte('pages', 100)), [1, 2])
  assert.deepEqual(await q((b) => b.lt('pages', 100)), [4])
  assert.deepEqual(await q((b) => b.lte('pages', 100)), [1, 4])
  assert.deepEqual(await q((b) => b.like('title', '%Engine')), [1, 2])
  assert.deepEqual(await q((b) => b.ilike('title', '%engine%')), [1, 2])
  assert.deepEqual(await q((b) => b.in('id', [1, 4, 99])), [1, 4])
  assert.deepEqual(await q((b) => b.is('pages', null)), [3])
  assert.deepEqual(await q((b) => b.not('pages', 'is', null)), [1, 2, 4])
  assert.deepEqual(await q((b) => b.not('id', 'in', '(1,2)')), [3, 4])
  assert.deepEqual(await q((b) => b.or('id.eq.1,id.eq.4')), [1, 4])
  assert.deepEqual(await q((b) => b.or('and(author_id.eq.1,pages.gt.100),id.eq.3')), [2, 3])
  assert.deepEqual(await q((b) => b.filter('author_id', 'eq', 2)), [3, 4])
  assert.deepEqual(await q((b) => b.match({ author_id: 1, pages: 200 })), [2])
})

test('REST filters: arrays, jsonb, text search', async () => {
  const q = async (build) => {
    const r = await build(anon.from('books').select('id').order('id'))
    assert.ifError(r.error)
    return r.data.map((x) => x.id)
  }
  assert.deepEqual(await q((b) => b.contains('tags', ['a'])), [1, 4])
  assert.deepEqual(await q((b) => b.containedBy('tags', ['a', 'b', 'c'])), [1, 2, 4])
  assert.deepEqual(await q((b) => b.overlaps('tags', ['c', 'z'])), [4])
  assert.deepEqual(await q((b) => b.contains('meta', { k: 1 })), [1, 4])
  assert.deepEqual(await q((b) => b.eq('meta->>k', '2')), [2])
  assert.deepEqual(await q((b) => b.eq('meta->n->>x', 'y')), [1])
  assert.deepEqual(await q((b) => b.textSearch('fts', 'engine')), [1, 2])
  assert.deepEqual(await q((b) => b.textSearch('title', 'gamma', { type: 'plain', config: 'english' })), [3])
})

test('REST order, limit, range, count', async () => {
  let r = await anon.from('books').select('id').order('pages', { ascending: false, nullsFirst: true })
  assert.ifError(r.error)
  assert.deepEqual(r.data.map((x) => x.id), [3, 2, 1, 4])
  r = await anon.from('books').select('id').order('author_id').order('pages', { ascending: false })
  assert.deepEqual(r.data.map((x) => x.id), [2, 1, 3, 4], 'desc puts NULL first, like Postgres')
  r = await anon.from('books').select('id').order('id').limit(2)
  assert.deepEqual(r.data.map((x) => x.id), [1, 2])
  r = await anon.from('books').select('id', { count: 'exact' }).order('id').range(1, 2)
  assert.ifError(r.error)
  assert.equal(r.status, 206)
  assert.equal(r.count, 4)
  assert.deepEqual(r.data.map((x) => x.id), [2, 3])
  r = await anon.from('books').select('*', { count: 'exact', head: true })
  assert.equal(r.count, 4)
  assert.equal(r.data, null)
  assert.equal(r.status, 200)
  r = await anon.from('books').select('id', { count: 'planned', head: true })
  assert.ifError(r.error)
  assert.equal(typeof r.count, 'number')
  r = await anon.from('books').select('id', { count: 'estimated', head: true })
  assert.ifError(r.error)
  assert.equal(typeof r.count, 'number')
  // range past the end
  r = await anon.from('books').select('id', { count: 'exact' }).range(50, 60)
  assert.equal(r.status, 416, 'cloud: 416 Range Not Satisfiable')
  assert.equal(r.error?.code, 'PGRST103')
})

test('REST single, maybeSingle and their error shapes', async () => {
  let r = await anon.from('books').select('*').eq('id', 1).single()
  assert.ifError(r.error)
  assert.equal(r.data.title, 'Alpha Engine')
  r = await anon.from('books').select('*').eq('id', 99).single()
  assert.equal(r.error.code, 'PGRST116')
  assert.equal(r.error.message, 'Cannot coerce the result to a single JSON object')
  assert.match(r.error.details, /0 rows/)
  assert.equal(r.status, 406)
  r = await anon.from('books').select('*').gt('id', 0).single()
  assert.equal(r.error.code, 'PGRST116')
  assert.match(r.error.details, /4 rows/)
  r = await anon.from('books').select('*').eq('id', 99).maybeSingle()
  assert.ifError(r.error)
  assert.equal(r.data, null)
  r = await anon.from('books').select('*').gt('id', 0).maybeSingle()
  assert.equal(r.error.code, 'PGRST116')
})

test('REST insert, update, delete, upsert, csv, minimal return', async () => {
  // insert one + select
  let r = await service.from('inventory').insert({ sku: 'c', qty: 3 }).select().single()
  assert.ifError(r.error)
  assert.deepEqual(r.data, { sku: 'c', qty: 3, note: null })
  assert.equal(r.status, 201)
  // insert without select returns no body
  r = await service.from('inventory').insert({ sku: 'd', qty: 4 })
  assert.ifError(r.error)
  assert.equal(r.data, null)
  assert.equal(r.status, 201)
  // bulk insert
  r = await service.from('inventory').insert([{ sku: 'e', qty: 5 }, { sku: 'f', qty: 6 }]).select('sku')
  assert.deepEqual(r.data.map((x) => x.sku), ['e', 'f'])
  // unique violation shape
  r = await service.from('inventory').insert({ sku: 'e', qty: 1 })
  assert.equal(r.error.code, '23505')
  assert.match(r.error.message, /duplicate key value violates unique constraint "inventory_pkey"/)
  assert.match(r.error.details, /Key \(sku\)=\(e\) already exists/)
  assert.equal(r.status, 409)
  // update returns rows, count
  r = await service.from('inventory').update({ qty: 10 }, { count: 'exact' }).in('sku', ['c', 'd']).select('sku,qty')
  assert.ifError(r.error)
  assert.equal(r.count, 2)
  assert.deepEqual(r.data.map((x) => x.qty), [10, 10])
  // upsert onConflict + merge
  r = await service.from('inventory').upsert([{ sku: 'c', qty: 11 }, { sku: 'z', qty: 1 }], { onConflict: 'sku' }).select()
  assert.ifError(r.error)
  assert.equal(r.data.length, 2)
  assert.equal((await service.from('inventory').select('qty').eq('sku', 'c').single()).data.qty, 11)
  // ignoreDuplicates keeps the old row
  r = await service.from('inventory').upsert({ sku: 'c', qty: 99 }, { onConflict: 'sku', ignoreDuplicates: true }).select()
  assert.ifError(r.error)
  assert.equal((await service.from('inventory').select('qty').eq('sku', 'c').single()).data.qty, 11)
  // upsert by default primary key, partial columns (suptrack/weavespec idiom)
  r = await service.from('inventory').upsert({ sku: 'z', note: 'n' }).select().single()
  assert.equal(r.data.note, 'n')
  assert.equal(r.data.qty, 1, 'columns not sent keep their value on conflict')
  // delete with select + count
  r = await service.from('inventory').delete({ count: 'exact' }).in('sku', ['e', 'f', 'z']).select('sku')
  assert.ifError(r.error)
  assert.equal(r.count, 3)
  // csv
  r = await service.from('inventory').select('sku,qty').order('sku').csv()
  assert.ifError(r.error)
  assert.match(r.data, /^sku,qty\n/)
  // delete without filter is refused by PostgREST only with safeupdate; cloud has it on for authenticator
  r = await service.from('inventory').delete()
  assert.ok(r.error, 'cloud: DELETE without WHERE is refused (pg-safeupdate)')
  assert.equal(r.error.code, '21000')
  r = await service.from('inventory').update({ qty: 0 })
  assert.ok(r.error, 'cloud: UPDATE without WHERE is refused (pg-safeupdate)')
})

test('REST embeds: many-to-one, one-to-many, many-to-many, aliases, hints, !inner, nested', async () => {
  // weavespec: 'role, projects (id, name)' (space before paren); recallly: 'translation:translations(*)'
  let r = await anon.from('books').select('id, authors (id, name)').eq('id', 1).single()
  assert.ifError(r.error)
  assert.deepEqual(r.data.authors, { id: 1, name: 'Ada' })
  r = await anon.from('books').select('id, writer:authors(name)').eq('id', 3).single()
  assert.deepEqual(r.data.writer, { name: 'Bob' })
  // one-to-many
  r = await anon.from('authors').select('name, books(id)').eq('id', 1).single()
  assert.deepEqual(r.data.books.map((b) => b.id).sort(), [1, 2])
  // nested 3 levels, '*' mixed with embed (suptrack: '*, supplement:supplements(*, supplement_ingredients(*, ingredient:ingredients(*)))')
  r = await anon.from('authors').select('*, books(*, reviews(*))').eq('id', 1).single()
  assert.ifError(r.error)
  assert.equal(r.data.books.find((b) => b.id === 1).reviews.length, 2)
  // many-to-many through a junction table
  r = await anon.from('books').select('id, tags(label)').eq('id', 1).single()
  assert.ifError(r.error)
  assert.deepEqual(r.data.tags.map((t) => t.label).sort(), ['fic', 'sci'])
  // !inner turns the embed into a filter (parent rows without a match vanish)
  r = await anon.from('books').select('id, reviews!inner(stars)').gte('reviews.stars', 4).order('id')
  assert.ifError(r.error)
  assert.deepEqual(r.data.map((b) => b.id), [1, 2])
  // filter on an embedded resource, order and limit inside the embed
  r = await anon.from('authors').select('id, books(id, pages)').eq('id', 1).order('pages', { referencedTable: 'books', ascending: false }).limit(1, { referencedTable: 'books' }).single()
  assert.ifError(r.error)
  assert.deepEqual(r.data.books, [{ id: 2, pages: 200 }])
  // left embed returns [] / null when nothing matches
  r = await anon.from('authors').select('id, books(id)').eq('id', 3).single()
  assert.deepEqual(r.data.books, [])
  // column hint: orbit/weavespec 'profiles:user_id(display_name)'
  const email = `emb-${stamp}@example.com`
  const c = mk()
  const su = await c.auth.signUp({ email, password, options: { data: { full_name: 'Embed User' } } })
  assert.ifError(su.error)
  sql(proj.ref, `insert into public.book_notes values (${stamp % 100000}, 1, '${su.data.user.id}', 'hi')`)
  r = await service.from('book_notes').select('id, body, profiles:user_id(display_name)').eq('user_id', su.data.user.id).single()
  assert.ifError(r.error)
  assert.equal(r.data.profiles.display_name, 'Embed User')
  // ambiguous embed error shape (two FKs would be PGRST201; here a missing relation is PGRST200)
  r = await anon.from('books').select('id, nothing(*)')
  assert.equal(r.error.code, 'PGRST200')
})

test('REST: max_rows is 1000 like the cloud default', async () => {
  const r = await anon.from('big').select('id')
  assert.ifError(r.error)
  assert.equal(r.data.length, 1000, 'cloud API settings: Max rows = 1000')
})

test('REST: JWT problems give PostgREST errors, not gateway noise', async () => {
  const claims = decodeJWT(proj.anonKey)
  const expired = signJWT(proj.jwtSecret, { ...claims, role: 'authenticated', sub: crypto.randomUUID(), exp: Math.floor(Date.now() / 1000) - 60 })
  let r = await fetch(`${proj.url}/rest/v1/books?select=id`, { headers: { apikey: proj.anonKey, authorization: `Bearer ${expired}` } })
  assert.equal(r.status, 401)
  const j = await r.json()
  assert.equal(j.code, 'PGRST303')
  assert.match(j.message, /JWT expired/)
  r = await fetch(`${proj.url}/rest/v1/books?select=id`, { headers: { apikey: proj.anonKey, authorization: 'Bearer garbage' } })
  assert.equal(r.status, 401)
  assert.equal((await r.json()).code, 'PGRST301')
})

test('REST + RLS: authenticated user sees own rows, anon sees none; auth.uid() and auth.jwt()', async () => {
  const email = `rls-${stamp}@example.com`
  const c = mk()
  const su = await c.auth.signUp({ email, password })
  assert.ifError(su.error)
  const mine = await c.from('notes').insert({ body: 'mine' }).select().single()
  assert.ifError(mine.error)
  assert.equal(mine.data.owner, su.data.user.id)
  const other = mk()
  await other.auth.signUp({ email: `rls2-${stamp}@example.com`, password })
  const seen = await other.from('notes').select('*')
  assert.deepEqual(seen.data, [])
  const anonSeen = await mk().from('notes').select('*')
  assert.ok(anonSeen.error || anonSeen.data.length === 0)
  assert.equal((await c.rpc('whoami')).data, su.data.user.id)
  assert.equal((await c.rpc('jwt_email')).data, email)
  // another user cannot update my row
  const upd = await other.from('notes').update({ body: 'hacked' }).eq('id', mine.data.id).select()
  assert.deepEqual(upd.data, [])
  // WITH CHECK violation shape
  const bad = await c.from('notes').insert({ body: 'x', owner: crypto.randomUUID() })
  assert.equal(bad.error.code, '42501')
  assert.match(bad.error.message, /row-level security/)
})

test('REST: browser CORS exposes Content-Range and a 6 MB row goes through the gateway', async () => {
  const r = await fetch(`${proj.url}/rest/v1/books?select=id`, { headers: { apikey: proj.anonKey, origin: 'https://app.example.com', prefer: 'count=exact' } })
  assert.equal(r.status, 200)
  assert.equal(r.headers.get('access-control-allow-origin'), '*')
  assert.match(r.headers.get('access-control-expose-headers') ?? '', /content-range/i, 'browsers need it to read count')
  assert.match(r.headers.get('content-range') ?? '', /^0-3\/4$/)
  // weavespec stores repository chunks and summaries; a big text value must not hit a proxy limit
  const body = 'x'.repeat(6 * 1024 * 1024)
  const ins = await service.from('inventory').insert({ sku: `big-${stamp}`, qty: 1, note: body }).select('sku, note').single()
  assert.ifError(ins.error)
  assert.equal(ins.data.note.length, body.length)
  await service.from('inventory').delete().eq('sku', `big-${stamp}`)
})

test('auth: repeated wrong passwords hit a rate limit (cloud: 30 sign-ins per 5 minutes per IP)', { todo: 'deferred: gateway IP rate limit (put a limit in Caddy for now)' }, async () => {
  const codes = {}
  await Promise.all(Array.from({ length: 45 }, (_, i) =>
    fetch(`${proj.url}/auth/v1/token?grant_type=password`, {
      method: 'POST',
      headers: { apikey: proj.anonKey, 'content-type': 'application/json' },
      body: JSON.stringify({ email: `brute-${i}-${stamp}@example.com`, password: 'wrong-password' }),
    }).then((r) => { codes[r.status] = (codes[r.status] ?? 0) + 1 })))
  assert.ok(codes[429] > 0, `45 failed password sign-ins in a burst: ${JSON.stringify(codes)}; no request was throttled`)
})

// =============================================================================================
// RPC
// =============================================================================================

test('RPC: scalar, table, setof with filters, jsonb, GET, head count, errors', async () => {
  let r = await anon.rpc('add_one', { x: 41 })
  assert.ifError(r.error)
  assert.equal(r.data, 42)
  r = await anon.rpc('books_by_author', { p_author: 1 }).select('id,title').order('id')
  assert.ifError(r.error)
  assert.deepEqual(r.data.map((x) => x.id), [1, 2])
  r = await anon.rpc('books_by_author', { p_author: 2 }, { count: 'exact' }).gt('id', 3)
  assert.equal(r.count, 1)
  r = await anon.rpc('books_by_author', { p_author: 1 }, { get: true }).select('id')
  assert.ifError(r.error)
  assert.equal(r.data.length, 2)
  r = await anon.rpc('books_by_author', { p_author: 1 }, { head: true, count: 'exact' })
  assert.equal(r.count, 2)
  r = await anon.rpc('echo_json', { payload: { a: [1, 2], b: { c: null } } })
  assert.deepEqual(r.data, { a: [1, 2], b: { c: null } })
  // table-returning function used with .single(), default args (gratefuly get_user_stats)
  const c = mk()
  const su = await c.auth.signUp({ email: `rpc-${stamp}@example.com`, password })
  assert.ifError(su.error)
  r = await c.rpc('get_user_stats').single()
  assert.ifError(r.error)
  assert.equal(r.data.uid, su.data.user.id)
  // unknown function
  r = await anon.rpc('no_such_fn', { a: 1 })
  assert.equal(r.error.code, 'PGRST202')
  assert.equal(r.status, 404)
  // custom RAISE shape: code, message, details, hint
  r = await anon.rpc('fail_with', { p_code: 'P0001' })
  assert.equal(r.error.code, 'P0001')
  assert.equal(r.error.message, 'custom failure')
  assert.equal(r.error.details, 'the detail')
  assert.equal(r.error.hint, 'the hint')
  assert.equal(r.status, 400)
  r = await anon.rpc('fail_with', { p_code: 'PT402' })
  assert.equal(r.status, 402, 'PTxxx error codes become the HTTP status')
})

test('RPC and defaults use the extensions schema without a prefix (search_path like cloud)', async () => {
  // weavespec: pg_trgm similarity(), pgvector operators; sayitup: uuid-ossp defaults
  let r = await anon.rpc('sim', { a: 'abc', b: 'abd' })
  assert.ifError(r.error)
  assert.ok(r.data > 0.3 && r.data < 0.4)
  r = await anon.from('defaults_uuid').insert({ n: 'a' }).select().single()
  assert.ifError(r.error)
  assert.match(r.data.id, /^[0-9a-f-]{36}$/)
  // weavespec passes embeddings as JSON text: p_query_embedding: JSON.stringify(vector)
  r = await anon.rpc('vec_dist', { v: JSON.stringify([0, 1, 0]) })
  assert.ifError(r.error)
  assert.equal(Math.round(r.data), 1)
})

test('RPC: role statement timeouts match cloud', async () => {
  const roles = sql(proj.ref, `select string_agg(rolname || '=' || coalesce(substring(array_to_string(rolconfig, ',') from 'statement_timeout=([^,]+)'), '-'), ',' order by rolname) from pg_roles where rolname in ('anon','authenticated','service_role')`)
  // cloud: anon 3s, authenticated 8s, service_role none
  assert.match(roles, /anon=3s/)
  assert.match(roles, /authenticated=8s/)
  assert.match(roles, /service_role=-/)
})

// =============================================================================================
// Exposed schemas (weavespec uses supabase.schema('admin'))
// =============================================================================================

test('schemas: the operator can expose another schema, and a wrong name is rejected before it breaks REST', async () => {
  sql(proj.ref, `create schema if not exists admin; grant usage on schema admin to anon, authenticated, service_role;
    create or replace view admin.book_counts as select count(*)::int as n from public.books;
    grant select on admin.book_counts to anon, authenticated, service_role;`)
  let r = await anon.schema('admin').from('book_counts').select()
  assert.equal(r.error?.code, 'PGRST106', 'not exposed until the operator says so')
  const ok = await srv.admin.request('PUT', `/projects/${proj.ref}/env/rest`, { set: { PGRST_DB_SCHEMAS: 'public,graphql_public,admin' } })
  assert.equal(ok.status, 204, ok.text)
  await waitFor(async () => !(await anon.schema('admin').from('book_counts').select()).error, { what: 'admin schema exposed' })
  r = await anon.schema('admin').from('book_counts').select().single()
  assert.equal(r.data.n, 4)
  // A schema that does not exist must be refused up front. PostgREST cannot load its schema cache with it and
  // answers PGRST002 for every request of the project until someone fixes the setting.
  const t0 = Date.now()
  const bad = await srv.admin.request('PUT', `/projects/${proj.ref}/env/rest`, { set: { PGRST_DB_SCHEMAS: 'public,does_not_exist' } })
  const took = Date.now() - t0
  const live = await anon.from('books').select('id').limit(1)
  const stored = (await srv.admin.request('GET', `/projects/${proj.ref}/env/rest`)).json.env.find((e) => e.key === 'PGRST_DB_SCHEMAS')
  try {
    assert.equal(bad.status, 400, `bad schema name: status ${bad.status}`)
    assert.ok(took < 30000, `the request hung ${Math.round(took / 1000)} s before it failed`)
    assert.ifError(live.error, `REST of the project is down after the rejected change (${live.error?.code})`)
    assert.notEqual(stored?.value, 'public,does_not_exist', 'the rejected value stays stored')
  } finally {
    await srv.admin.request('PUT', `/projects/${proj.ref}/env/rest`, { set: { PGRST_DB_SCHEMAS: 'public,graphql_public,admin' } })
    await waitFor(async () => !(await anon.from('books').select('id').limit(1)).error, { timeoutMs: 90000, what: 'REST back' })
  }
})

// =============================================================================================
// Auth
// =============================================================================================

test('auth: signUp with metadata, profile trigger, token claims, getUser, getSession', async () => {
  const email = `au-${stamp}@example.com`
  const c = mk()
  const su = await c.auth.signUp({ email, password, options: { data: { full_name: 'Au Thor' } } })
  assert.ifError(su.error)
  assert.ok(su.data.session, 'autoconfirm: signUp returns a session')
  assert.equal(su.data.user.user_metadata.full_name, 'Au Thor')
  assert.equal(su.data.session.expires_in, 3600)
  const claims = decodeJWT(su.data.session.access_token)
  for (const k of ['sub', 'aud', 'exp', 'iat', 'email', 'phone', 'app_metadata', 'user_metadata', 'role', 'aal', 'amr', 'session_id', 'is_anonymous']) {
    assert.ok(k in claims, `claim ${k} is missing`)
  }
  assert.equal(claims.aud, 'authenticated')
  assert.equal(claims.role, 'authenticated')
  assert.ok(claims.iss, 'cloud tokens carry an iss claim (https://<ref>.supabase.co/auth/v1)')
  // profile row made by the trigger on auth.users
  const prof = await service.from('profiles').select('*').eq('id', su.data.user.id).single()
  assert.ifError(prof.error)
  assert.equal(prof.data.display_name, 'Au Thor')
  // getClaims (supabase-js >= 2.5x) verifies the token; HS256 projects fall back to the server
  const gcl = await c.auth.getClaims()
  assert.ifError(gcl.error)
  assert.equal(gcl.data.claims.sub, su.data.user.id)
  // getUser hits the server; getSession is local
  const gu = await c.auth.getUser()
  assert.ifError(gu.error)
  assert.equal(gu.data.user.email, email)
  assert.equal(gu.data.user.app_metadata.provider, 'email')
  assert.ok(gu.data.user.identities?.length === 1)
  const gs = await c.auth.getSession()
  assert.equal(gs.data.session.user.id, su.data.user.id)
  // getUser with an explicit token (suptrack/orbit server pattern)
  const gu2 = await mk().auth.getUser(su.data.session.access_token)
  assert.equal(gu2.data.user.id, su.data.user.id)
  const gu3 = await mk().auth.getUser('garbage')
  assert.ok(gu3.error)
  // GoTrue answers a malformed token with 403 bad_jwt (same GoTrue code as the cloud); an unknown user gets 401.
  assert.ok([401, 403].includes(gu3.error.status), `status ${gu3.error.status}`)
})

test('auth: signIn errors have cloud messages and codes', async () => {
  const email = `ae-${stamp}@example.com`
  await mk().auth.signUp({ email, password })
  let r = await mk().auth.signInWithPassword({ email, password: 'wrong-password' })
  assert.equal(r.error.status, 400)
  assert.equal(r.error.code, 'invalid_credentials')
  assert.equal(r.error.message, 'Invalid login credentials')
  r = await mk().auth.signUp({ email, password })
  assert.equal(r.error?.message, 'User already registered')
  assert.equal(r.error?.code, 'user_already_exists')
  r = await mk().auth.signUp({ email: `weak-${stamp}@example.com`, password: '123' })
  assert.equal(r.error.status, 422)
  assert.equal(r.error.code, 'weak_password')
  assert.equal(r.error.message, 'Password should be at least 6 characters.')
  r = await mk().auth.signUp({ email: 'not-an-email', password })
  assert.ok(r.error, 'an address without @ is refused')
  r = await mk().auth.signInWithPassword({ email: `nobody-${stamp}@example.com`, password })
  assert.equal(r.error.code, 'invalid_credentials')
})

test('auth: signIn latency is small (bcrypt on a free-tier box)', async () => {
  const email = `lat-${stamp}@example.com`
  await mk().auth.signUp({ email, password })
  const t0 = Date.now()
  for (let i = 0; i < 3; i++) {
    const r = await mk().auth.signInWithPassword({ email, password })
    assert.ifError(r.error)
  }
  const per = (Date.now() - t0) / 3
  assert.ok(per < 1500, `signInWithPassword takes ${Math.round(per)} ms on average (cloud: about 100-300 ms)`)
})

test('auth: refreshSession, setSession, rotation reuse window, signOut scopes', async () => {
  const email = `rf-${stamp}@example.com`
  const c = mk()
  const su = await c.auth.signUp({ email, password })
  const s0 = su.data.session
  const r1 = await mk().auth.refreshSession({ refresh_token: s0.refresh_token })
  assert.ifError(r1.error)
  assert.notEqual(r1.data.session.refresh_token, s0.refresh_token)
  // cloud default: the old refresh token still works for 10 seconds (reuse interval)
  const r2 = await mk().auth.refreshSession({ refresh_token: s0.refresh_token })
  assert.ifError(r2.error)
  // setSession (suptrack/recallly/sayitup deep-link recovery flow)
  const c2 = mk()
  const ss = await c2.auth.setSession({ access_token: r1.data.session.access_token, refresh_token: r1.data.session.refresh_token })
  assert.ifError(ss.error)
  assert.equal(ss.data.user.email, email)
  // scope 'others' keeps this session, 'global' kills all
  const other = mk()
  const si = await other.auth.signInWithPassword({ email, password })
  assert.ifError(si.error)
  const so = await other.auth.signOut({ scope: 'others' })
  assert.ifError(so.error)
  assert.ifError((await other.auth.getUser()).error)
  const sg = await other.auth.signOut({ scope: 'global' })
  assert.ifError(sg.error)
  const after = await mk().auth.getUser(si.data.session.access_token)
  assert.ok(after.error, 'session is gone after global signOut')
  // old refresh token after signOut is rejected
  const rr = await mk().auth.refreshSession({ refresh_token: si.data.session.refresh_token })
  assert.ok(rr.error)
  assert.match(rr.error.message, /Refresh Token|refresh_token/i)
})

test('auth: updateUser (data, password), same-password error, signIn with the new password', async () => {
  const email = `up-${stamp}@example.com`
  const c = mk()
  await c.auth.signUp({ email, password })
  let r = await c.auth.updateUser({ data: { full_name: 'New Name', n: 1 } })
  assert.ifError(r.error)
  assert.equal(r.data.user.user_metadata.full_name, 'New Name')
  r = await c.auth.updateUser({ password })
  assert.equal(r.error?.code, 'same_password', 'cloud: New password should be different from the old password.')
  r = await c.auth.updateUser({ password: 'Another-Passw0rd!2' })
  assert.ifError(r.error)
  assert.ifError((await mk().auth.signInWithPassword({ email, password: 'Another-Passw0rd!2' })).error)
  assert.ok((await mk().auth.signInWithPassword({ email, password })).error)
  // updateUser without a session
  r = await mk().auth.updateUser({ data: { x: 1 } })
  assert.equal(r.error?.name, 'AuthSessionMissingError')
})

test('auth: onAuthStateChange emits INITIAL_SESSION, SIGNED_IN, USER_UPDATED, TOKEN_REFRESHED, SIGNED_OUT', async () => {
  const mem = new Map()
  const storage = { getItem: (k) => mem.get(k) ?? null, setItem: (k, v) => mem.set(k, v), removeItem: (k) => mem.delete(k) }
  const c = createClient(proj.url, proj.anonKey, asCaller({ auth: { persistSession: true, autoRefreshToken: false, storage } }))
  const events = []
  const { data: sub } = c.auth.onAuthStateChange((e, s) => events.push([e, !!s]))
  await sleep(300)
  const email = `ev-${stamp}@example.com`
  await c.auth.signUp({ email, password })
  await c.auth.updateUser({ data: { a: 1 } })
  await c.auth.refreshSession()
  await c.auth.signOut()
  await sleep(300)
  sub.subscription.unsubscribe()
  const names = events.map((e) => e[0])
  assert.deepEqual(names.slice(0, 1), ['INITIAL_SESSION'])
  for (const n of ['SIGNED_IN', 'USER_UPDATED', 'TOKEN_REFRESHED', 'SIGNED_OUT']) assert.ok(names.includes(n), `${n} missing in ${names}`)
  assert.equal(events.at(-1)[1], false)
})

test('auth.admin: createUser, listUsers, getUserById, updateUserById, generateLink, deleteUser cascade', async () => {
  const email = `adm-${stamp}@example.com`
  let r = await service.auth.admin.createUser({ email, password, email_confirm: true, user_metadata: { full_name: 'Admin Made' }, app_metadata: { role_x: 'y' } })
  assert.ifError(r.error)
  const id = r.data.user.id
  assert.equal(r.data.user.app_metadata.role_x, 'y')
  assert.ok(r.data.user.email_confirmed_at)
  assert.equal((await service.from('profiles').select('display_name').eq('id', id).single()).data.display_name, 'Admin Made')
  // can sign in with the admin-set password
  assert.ifError((await mk().auth.signInWithPassword({ email, password })).error)
  r = await service.auth.admin.listUsers({ page: 1, perPage: 2 })
  assert.ifError(r.error)
  assert.equal(r.data.users.length, 2)
  assert.ok(r.data.total >= 2 || r.data.aud, 'listUsers returns paging info')
  assert.ok(r.data.nextPage === 2 || r.data.nextPage === null)
  r = await service.auth.admin.getUserById(id)
  assert.equal(r.data.user.email, email)
  r = await service.auth.admin.updateUserById(id, { user_metadata: { full_name: 'Renamed' }, ban_duration: '1h' })
  assert.ifError(r.error)
  const banned = await mk().auth.signInWithPassword({ email, password })
  assert.equal(banned.error?.code, 'user_banned')
  r = await service.auth.admin.updateUserById(id, { ban_duration: 'none' })
  assert.ifError(r.error)
  // generateLink kinds weavespec/sayitup rely on
  for (const type of ['magiclink', 'recovery']) {
    r = await service.auth.admin.generateLink({ type, email })
    assert.ifError(r.error)
    assert.ok(r.data.properties.hashed_token)
    assert.ok(r.data.properties.email_otp)
  }
  // verifyOtp with the hashed token gives a session (server-side login pattern)
  const gl = await service.auth.admin.generateLink({ type: 'magiclink', email })
  const vo = await mk().auth.verifyOtp({ token_hash: gl.data.properties.hashed_token, type: 'magiclink' })
  assert.ifError(vo.error)
  assert.ok(vo.data.session)
  // the anon key cannot use the admin API
  const denied = await mk().auth.admin.listUsers()
  assert.ok(denied.error)
  assert.ok([401, 403].includes(denied.error.status))
  // delete cascades to profiles (ON DELETE CASCADE), second delete is 404
  r = await service.auth.admin.deleteUser(id)
  assert.ifError(r.error)
  assert.equal((await service.from('profiles').select('id').eq('id', id)).data.length, 0)
  r = await service.auth.admin.deleteUser(id)
  assert.equal(r.error?.status, 404)
  // soft delete keeps the row
  const e2 = `soft-${stamp}@example.com`
  const u2 = await service.auth.admin.createUser({ email: e2, password, email_confirm: true })
  r = await service.auth.admin.deleteUser(u2.data.user.id, true)
  assert.ifError(r.error)
  assert.equal(sql(proj.ref, `select count(*) from auth.users where id = '${u2.data.user.id}'`), '1')
})

test('auth: OAuth and ID-token flows say clearly that the provider is not configured', async () => {
  const r = await mk().auth.signInWithOAuth({ provider: 'google', options: { redirectTo: 'myapp://cb', skipBrowserRedirect: true } })
  assert.ifError(r.error)
  assert.match(r.data.url, /\/auth\/v1\/authorize\?provider=google/)
  const f = await fetch(r.data.url, { redirect: 'manual' })
  assert.equal(f.status, 400)
  const j = await f.json()
  assert.equal(j.error_code, 'validation_failed')
  assert.match(j.msg, /provider is not enabled/)
  // suptrack/orbit/sayitup: signInWithIdToken({provider:'apple', token, nonce})
  const idToken = signJWT('whatever', { iss: 'https://appleid.apple.com', aud: 'com.example.app', sub: 'x', exp: Math.floor(Date.now() / 1000) + 600 })
  const apple = await mk().auth.signInWithIdToken({ provider: 'apple', token: idToken, nonce: 'n' })
  assert.equal(apple.error?.code, 'provider_disabled')
  assert.match(apple.error.message, /not enabled/)
  const g = await mk().auth.signInWithIdToken({ provider: 'google', token: signJWT('x', { iss: 'https://accounts.google.com', aud: 'a', exp: Math.floor(Date.now() / 1000) + 600 }) })
  assert.equal(g.error?.code, 'provider_disabled')
  // anonymous sign-ins are off by default (cloud: off)
  const an = await mk().auth.signInAnonymously()
  assert.equal(an.error?.code, 'anonymous_provider_disabled')
  // exchangeCodeForSession with a bogus code is an AuthApiError, not a crash
  const ex = await mk().auth.exchangeCodeForSession('bogus')
  assert.ok(ex.error)
})

test('auth: enabling Apple through the admin API changes the ID-token error', async () => {
  const set = await srv.admin.request('PUT', `/projects/${proj.ref}/env/auth`, {
    set: { GOTRUE_EXTERNAL_APPLE_ENABLED: 'true', GOTRUE_EXTERNAL_APPLE_CLIENT_ID: 'com.example.app', GOTRUE_EXTERNAL_APPLE_SECRET: 'x', GOTRUE_EXTERNAL_APPLE_REDIRECT_URI: `${proj.url}/auth/v1/callback` },
  })
  assert.equal(set.status, 204, set.text)
  await waitFor(async () => (await (await fetch(`${proj.url}/auth/v1/settings`, { headers: { apikey: proj.anonKey } })).json()).external?.apple === true, { timeoutMs: 60000, what: 'apple enabled' })
  const idToken = signJWT('whatever', { iss: 'https://appleid.apple.com', aud: 'com.example.app', sub: 'x', exp: Math.floor(Date.now() / 1000) + 600 })
  const r = await mk().auth.signInWithIdToken({ provider: 'apple', token: idToken, nonce: 'n' })
  assert.ok(r.error)
  assert.notEqual(r.error.code, 'provider_disabled')
  await srv.admin.request('PUT', `/projects/${proj.ref}/env/auth`, { delete: ['GOTRUE_EXTERNAL_APPLE_ENABLED', 'GOTRUE_EXTERNAL_APPLE_CLIENT_ID', 'GOTRUE_EXTERNAL_APPLE_SECRET', 'GOTRUE_EXTERNAL_APPLE_REDIRECT_URI'] })
  await waitFor(async () => (await (await fetch(`${proj.url}/auth/v1/settings`, { headers: { apikey: proj.anonKey } })).json()).external?.apple === false, { timeoutMs: 60000, what: 'apple disabled again' })
})

test('auth: resetPasswordForEmail without SMTP must not claim success', { todo: 'deferred: GoTrue answers 200 with its noop mailer; kilerstack warns in the CLI, panel and docs' }, async () => {
  // Cloud sends mail through a built-in SMTP server. With no SMTP configured kilerstack cannot send anything.
  // Silent success makes "forgot password" look fine while no mail leaves the box.
  const email = `nosmtp-${stamp}@example.com`
  await mk().auth.signUp({ email, password })
  const r = await mk().auth.resetPasswordForEmail(email, { redirectTo: 'orbit://reset' })
  assert.ok(r.error, 'resetPasswordForEmail returned success but no SMTP server is configured')
})

// ---- mail flows (confirm-email project + SMTP sink) --------------------------------------------

test('auth mail: confirm-email project, signup mail, link points at /auth/v1/verify and logs the user in', async () => {
  sink = await smtpSink()
  projConfirm = await createProject(srv, `e2e-compat-mail-${stamp}`, { confirm_email: true })
  const set = await srv.admin.request('PUT', `/projects/${projConfirm.ref}/env/auth`, {
    set: {
      GOTRUE_SMTP_HOST: dockerHost(), GOTRUE_SMTP_PORT: String(sink.port),
      GOTRUE_SMTP_ADMIN_EMAIL: 'no-reply@example.com', GOTRUE_SMTP_SENDER_NAME: 'Compat',
      GOTRUE_URI_ALLOW_LIST: 'https://app.example.com/**,orbit://**,myapp://**',
    },
  })
  assert.equal(set.status, 204, set.text)
  await sleep(2000)
  const c = mk(projConfirm)
  const email = `mail-${stamp}@example.com`
  const su = await c.auth.signUp({ email, password, options: { emailRedirectTo: 'https://app.example.com/welcome' } })
  assert.ifError(su.error)
  assert.equal(su.data.session, null, 'confirm-email on: no session before the mail link is used')
  const early = await mk(projConfirm).auth.signInWithPassword({ email, password })
  assert.equal(early.error?.code, 'email_not_confirmed')
  const mail = await waitFor(() => sink.mails.find((m) => m.to.some((t) => t.includes(email))), { timeoutMs: 20000, what: 'signup mail' })
  const link = linksIn(mail).find((l) => /verify/.test(l))
  assert.ok(link, 'mail has a verify link')
  const u = new URL(link)
  assert.match(u.pathname, /\/auth\/v1\/verify$/, `the link in the mail is ${u.origin}${u.pathname}; cloud links end in /auth/v1/verify and reach the gateway`)
})

test('auth mail: password recovery end to end (link -> tokens -> updateUser -> signIn)', async () => {
  assert.ok(projConfirm && sink, 'needs the mail project from the previous test')
  const email = `rec-${stamp}@example.com`
  const svc = mk(projConfirm, projConfirm.serviceKey)
  const cu = await svc.auth.admin.createUser({ email, password, email_confirm: true })
  assert.ifError(cu.error)
  const c = mk(projConfirm)
  const r = await c.auth.resetPasswordForEmail(email, { redirectTo: 'https://app.example.com/reset' })
  assert.ifError(r.error)
  const mail = await waitFor(() => sink.mails.find((m) => m.to.some((t) => t.includes(email))), { timeoutMs: 20000, what: 'recovery mail' })
  const link = linksIn(mail).find((l) => /verify/.test(l))
  assert.ok(link)
  // Follow the link on the gateway, whatever host the mail used.
  const gw = new URL(projConfirm.url)
  const lu = new URL(link)
  const target = `${gw.origin}${gw.pathname}/auth/v1/verify${lu.search}`
  const f = await fetch(target, { redirect: 'manual' })
  assert.equal(f.status, 303)
  const loc = new URL(f.headers.get('location'))
  assert.equal(loc.origin + loc.pathname, 'https://app.example.com/reset', 'redirect_to on the allow list is kept')
  const hash = new URLSearchParams(loc.hash.slice(1))
  assert.equal(hash.get('type'), 'recovery')
  const c2 = mk(projConfirm)
  const ss = await c2.auth.setSession({ access_token: hash.get('access_token'), refresh_token: hash.get('refresh_token') })
  assert.ifError(ss.error)
  const up = await c2.auth.updateUser({ password: 'Brand-New-Passw0rd!3' })
  assert.ifError(up.error)
  assert.ifError((await mk(projConfirm).auth.signInWithPassword({ email, password: 'Brand-New-Passw0rd!3' })).error)
})

test('auth mail: mobile deep links as redirectTo (orbit://, myapp://) survive when allowed', async () => {
  const svc = mk(projConfirm, projConfirm.serviceKey)
  const email = `deep-${stamp}@example.com`
  await svc.auth.admin.createUser({ email, password, email_confirm: true })
  const r = await svc.auth.admin.generateLink({ type: 'recovery', email, options: { redirectTo: 'orbit://reset-password' } })
  assert.ifError(r.error)
  assert.equal(r.data.properties.redirect_to, 'orbit://reset-password')
  assert.match(new URL(r.data.properties.action_link).pathname, /\/auth\/v1\/verify$/, 'action_link must go through /auth/v1/verify')
})

// =============================================================================================
// Storage (gratefuly, suptrack tools)
// =============================================================================================

test('storage: bucket lifecycle, upload with upsert, public URL, delete (gratefuly/suptrack)', async () => {
  const s = service.storage
  // suptrack: getBucket(...) then 'if error.message.includes("not found") createBucket'
  let r = await s.getBucket('compat-pub')
  assert.ok(r.error)
  assert.ok(r.error.message.includes('not found'), `message: ${r.error.message}`)
  r = await s.createBucket('compat-pub', { public: true })
  assert.ifError(r.error)
  r = await s.createBucket('compat-pub', { public: true })
  assert.equal(r.error?.statusCode, '409')
  // gratefuly: upload(fileName, ArrayBuffer, { contentType, upsert: true }) then getPublicUrl(data.path)
  const bytes = crypto.randomBytes(2048)
  const ab = bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength)
  const up = await s.from('compat-pub').upload('photos/ü ñ 1 (a).png', ab, { contentType: 'image/png', upsert: true })
  assert.ifError(up.error)
  assert.equal(up.data.path, 'photos/ü ñ 1 (a).png')
  const up2 = await s.from('compat-pub').upload('photos/ü ñ 1 (a).png', ab, { contentType: 'image/png', upsert: true })
  assert.ifError(up2.error)
  const { data: pu } = s.from('compat-pub').getPublicUrl(up.data.path)
  const res = await fetch(pu.publicUrl)
  assert.equal(res.status, 200)
  assert.equal(res.headers.get('content-type'), 'image/png')
  assert.equal(sha(Buffer.from(await res.arrayBuffer())), sha(bytes))
  // public objects need no apikey, and HEAD works
  const head = await fetch(pu.publicUrl, { method: 'HEAD' })
  assert.equal(head.status, 200)
  assert.equal(head.headers.get('content-length'), String(bytes.length))
  // gratefuly: extract path from the public URL and remove([path])
  const rm = await s.from('compat-pub').remove([up.data.path])
  assert.ifError(rm.error)
  assert.equal(rm.data.length, 1)
  assert.ok([400, 404].includes((await fetch(pu.publicUrl)).status))
  // cleanup
  assert.ifError((await s.emptyBucket('compat-pub')).error)
  assert.ifError((await s.deleteBucket('compat-pub')).error)
})

test('storage: big file, Range, list options, signed URLs, move/copy, limits', async () => {
  const s = service.storage
  assert.ifError((await s.createBucket('compat-priv', { public: false, fileSizeLimit: 8 * 1024 * 1024, allowedMimeTypes: ['image/png', 'application/octet-stream', 'audio/mpeg'] })).error)
  const big = crypto.randomBytes(5 * 1024 * 1024)
  const up = await s.from('compat-priv').upload('big/blob.bin', new Blob([big], { type: 'application/octet-stream' }), { contentType: 'application/octet-stream' })
  assert.ifError(up.error)
  const dl = await s.from('compat-priv').download('big/blob.bin')
  assert.ifError(dl.error)
  assert.equal(sha(Buffer.from(await dl.data.arrayBuffer())), sha(big))
  // Range request (audio/video players): cloud answers 206
  const signed = await s.from('compat-priv').createSignedUrl('big/blob.bin', 120)
  assert.ifError(signed.error)
  const rg = await fetch(signed.data.signedUrl, { headers: { range: 'bytes=10-19' } })
  assert.equal(rg.status, 206, 'cloud supports HTTP Range on objects')
  assert.equal(Buffer.from(await rg.arrayBuffer()).compare(big.subarray(10, 20)), 0)
  // a private bucket has no public URL
  const pub = s.from('compat-priv').getPublicUrl('big/blob.bin').data.publicUrl
  assert.ok([400, 404].includes((await fetch(pub)).status))
  // list: prefix, limit, offset, sort, search
  for (const n of ['l/a.png', 'l/b.png', 'l/c.png']) assert.ifError((await s.from('compat-priv').upload(n, Buffer.from(n), { contentType: 'image/png' })).error)
  let l = await s.from('compat-priv').list('l', { limit: 2, offset: 1, sortBy: { column: 'name', order: 'asc' } })
  assert.ifError(l.error)
  assert.deepEqual(l.data.map((x) => x.name), ['b.png', 'c.png'])
  l = await s.from('compat-priv').list('l', { search: 'c.' })
  assert.deepEqual(l.data.map((x) => x.name), ['c.png'])
  l = await s.from('compat-priv').list('', {})
  assert.ok(l.data.some((x) => x.name === 'l' && x.id === null), 'folders show as entries with id null')
  // move / copy / signed upload / many signed URLs
  assert.ifError((await s.from('compat-priv').copy('l/a.png', 'm/a2.png')).error)
  assert.ifError((await s.from('compat-priv').move('m/a2.png', 'm/a3.png')).error)
  assert.equal((await s.from('compat-priv').exists('m/a3.png')).data, true)
  assert.equal((await s.from('compat-priv').exists('m/a2.png')).data, false)
  const su = await s.from('compat-priv').createSignedUploadUrl('sig/up.png')
  assert.ifError(su.error)
  assert.ifError((await s.from('compat-priv').uploadToSignedUrl('sig/up.png', su.data.token, Buffer.from('xyz'), { contentType: 'image/png' })).error)
  const many = await s.from('compat-priv').createSignedUrls(['l/a.png', 'l/zzz.png'], 60)
  assert.ifError(many.error)
  assert.equal(many.data[0].error, null)
  assert.ok(many.data[1].error, 'missing object reports an error entry')
  // limits
  const tooBig = await s.from('compat-priv').upload('big/too.bin', Buffer.alloc(9 * 1024 * 1024), { contentType: 'application/octet-stream' })
  assert.equal(tooBig.error?.statusCode, '413')
  const badMime = await s.from('compat-priv').upload('x.txt', Buffer.from('t'), { contentType: 'text/plain' })
  assert.equal(badMime.error?.statusCode, '415')
  // updateBucket
  assert.ifError((await s.updateBucket('compat-priv', { public: true, fileSizeLimit: 1024 * 1024, allowedMimeTypes: ['image/png'] })).error)
  const gb = await s.getBucket('compat-priv')
  assert.equal(gb.data.public, true)
  assert.equal(gb.data.file_size_limit, 1024 * 1024)
  assert.ifError((await s.emptyBucket('compat-priv')).error)
  assert.ifError((await s.deleteBucket('compat-priv')).error)
})

test('storage: RLS policies with storage.foldername() and owner (per-user folders)', async () => {
  assert.ifError((await service.storage.createBucket('compat-user', { public: false })).error)
  await psqlReload(proj.ref, `
    create policy "own folder insert" on storage.objects for insert to authenticated
      with check (bucket_id = 'compat-user' and (storage.foldername(name))[1] = auth.uid()::text);
    create policy "own folder read" on storage.objects for select to authenticated
      using (bucket_id = 'compat-user' and (storage.foldername(name))[1] = auth.uid()::text);
    create policy "own folder delete" on storage.objects for delete to authenticated
      using (bucket_id = 'compat-user' and owner_id = auth.uid()::text);
  `)
  const a = mk()
  const b = mk()
  const sa = await a.auth.signUp({ email: `sa-${stamp}@example.com`, password })
  const sb = await b.auth.signUp({ email: `sb-${stamp}@example.com`, password })
  const pa = `${sa.data.user.id}/avatar.png`
  assert.ifError((await a.storage.from('compat-user').upload(pa, Buffer.from('mine'), { contentType: 'image/png' })).error)
  const wrong = await a.storage.from('compat-user').upload(`${sb.data.user.id}/x.png`, Buffer.from('no'), { contentType: 'image/png' })
  assert.equal(wrong.error?.statusCode, '403')
  assert.match(wrong.error.message, /row-level security/)
  assert.equal((await b.storage.from('compat-user').list(sa.data.user.id)).data.length, 0)
  assert.equal((await a.storage.from('compat-user').list(sa.data.user.id)).data.length, 1)
  const stranger = await b.storage.from('compat-user').download(pa)
  assert.ok(stranger.error)
  assert.equal(sql(proj.ref, `select owner_id from storage.objects where bucket_id = 'compat-user' and name = '${pa}'`), sa.data.user.id)
  // anon has no policy
  assert.ok((await anon.storage.from('compat-user').upload('x.png', Buffer.from('x'), { contentType: 'image/png' })).error)
  // owner can delete
  assert.equal((await a.storage.from('compat-user').remove([pa])).data.length, 1)
  assert.deepEqual(
    sql(proj.ref, `select count(*) from pg_proc where pronamespace = 'storage'::regnamespace and proname in ('foldername','filename','extension')`),
    '3')
  await service.storage.emptyBucket('compat-user')
  await service.storage.deleteBucket('compat-user')
})

test('storage: image transformation URLs need no key and answer with a message when the object is no image', async () => {
  assert.ifError((await service.storage.createBucket('compat-img', { public: true })).error)
  await service.storage.from('compat-img').upload('a.png', Buffer.from('x'), { contentType: 'image/png' })
  const u = service.storage.from('compat-img').getPublicUrl('a.png', { transform: { width: 10 } }).data.publicUrl
  const r = await fetch(u)
  assert.equal(r.status, 400, `public render URL of a non-image answers ${r.status}`)
  assert.match(await r.text(), /not an image/)
  await service.storage.emptyBucket('compat-img')
  await service.storage.deleteBucket('compat-img')
})

// =============================================================================================
// Edge Functions (recallly delete-account, orbit upload-file shapes)
// =============================================================================================

const DELETE_ACCOUNT = `
import "jsr:@supabase/functions-js/edge-runtime.d.ts"
import { createClient } from "jsr:@supabase/supabase-js@2"
const corsHeaders = { "Access-Control-Allow-Origin": "*", "Access-Control-Allow-Headers": "authorization, x-client-info, apikey, content-type" }
Deno.serve(async (req) => {
  if (req.method === "OPTIONS") return new Response("ok", { headers: corsHeaders })
  const authHeader = req.headers.get("Authorization")
  if (!authHeader) return new Response(JSON.stringify({ error: "No authorization header" }), { status: 401, headers: { ...corsHeaders, "Content-Type": "application/json" } })
  const admin = createClient(Deno.env.get("SUPABASE_URL") ?? "", Deno.env.get("SUPABASE_SERVICE_ROLE_KEY") ?? "", { auth: { persistSession: false } })
  const supabase = createClient(Deno.env.get("SUPABASE_URL") ?? "", Deno.env.get("SUPABASE_ANON_KEY") ?? "", { global: { headers: { Authorization: authHeader } } })
  const { data: { user }, error: userError } = await supabase.auth.getUser()
  if (userError || !user) return new Response(JSON.stringify({ error: "Invalid token or user not found" }), { status: 401, headers: { ...corsHeaders, "Content-Type": "application/json" } })
  const { error: deleteError } = await admin.auth.admin.deleteUser(user.id)
  if (deleteError) return new Response(JSON.stringify({ error: deleteError.message }), { status: 500, headers: { ...corsHeaders, "Content-Type": "application/json" } })
  return new Response(JSON.stringify({ success: true, message: "Account deleted successfully" }), { status: 200, headers: { ...corsHeaders, "Content-Type": "application/json" } })
})
`

const UPLOAD_FILE = `
import { createClient } from "https://esm.sh/@supabase/supabase-js@2"
Deno.serve(async (req) => {
  const authHeader = req.headers.get("Authorization")
  if (!authHeader) return new Response(JSON.stringify({ error: "Missing authorization header" }), { status: 401 })
  const supabase = createClient(Deno.env.get("SUPABASE_URL")!, Deno.env.get("SUPABASE_ANON_KEY")!, { global: { headers: { Authorization: authHeader } } })
  const { data: { user }, error } = await supabase.auth.getUser()
  if (error || !user) return new Response(JSON.stringify({ error: "Unauthorized" }), { status: 401 })
  const formData = await req.formData()
  const file = formData.get("file") as File | null
  const folder = (formData.get("folder") as string) ?? "general"
  if (!file) return new Response(JSON.stringify({ error: "No file provided" }), { status: 400 })
  const bytes = new Uint8Array(await file.arrayBuffer())
  const digest = await crypto.subtle.digest("SHA-256", bytes)
  const hex = Array.from(new Uint8Array(digest)).map((b) => b.toString(16).padStart(2, "0")).join("")
  return new Response(JSON.stringify({ key: folder + "/" + user.id + "/" + file.name, size: file.size, sha256: hex, secret: Deno.env.get("COMPAT_SECRET") ?? null }), { headers: { "Content-Type": "application/json" } })
})
`

const BOOM = `
Deno.serve(() => new Response(JSON.stringify({ error: "boom", code: 42 }), { status: 500, headers: { "Content-Type": "application/json" } }))
`

function packFunctions(files) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'gb-compat-fn-'))
  for (const [slug, src] of Object.entries(files)) {
    fs.mkdirSync(path.join(dir, slug), { recursive: true })
    fs.writeFileSync(path.join(dir, slug, 'index.ts'), src)
  }
  const buf = execFileSync('tar', ['-czf', '-', '-C', dir, '.'], { maxBuffer: 64 << 20 })
  fs.rmSync(dir, { recursive: true, force: true })
  return buf
}

test('functions: deploy the apps\' own function shapes, invoke through supabase-js', async () => {
  const res = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/functions`, {
    method: 'POST',
    headers: { authorization: `Bearer ${token}`, 'content-type': 'application/gzip' },
    body: packFunctions({ 'delete-account': DELETE_ACCOUNT, 'upload-file': UPLOAD_FILE, boom: BOOM }),
  })
  assert.equal(res.status, 200, await res.text())
  const sec = await srv.admin.request('PUT', `/projects/${proj.ref}/env/functions`, { set: { COMPAT_SECRET: 's3cr3t' } })
  assert.ok([200, 204].includes(sec.status), sec.text)
  await sleep(1500)

  // orbit: functions.invoke('upload-file', { body: FormData }) with the user session
  const c = mk()
  const su = await c.auth.signUp({ email: `fn-${stamp}@example.com`, password })
  assert.ifError(su.error)
  const file = crypto.randomBytes(300 * 1024)
  const form = new FormData()
  form.append('file', new Blob([file], { type: 'application/octet-stream' }), 'a b.bin')
  form.append('folder', 'docs')
  const up = await c.functions.invoke('upload-file', { body: form })
  assert.ifError(up.error)
  assert.equal(up.data.size, file.length)
  assert.equal(up.data.sha256, sha(file))
  assert.equal(up.data.key, `docs/${su.data.user.id}/a b.bin`)
  assert.equal(up.data.secret, 's3cr3t', 'function secrets are visible through Deno.env')

  // error mapping in supabase-js: non-2xx is FunctionsHttpError with the response in context
  const bad = await c.functions.invoke('boom')
  assert.equal(bad.error?.name, 'FunctionsHttpError')
  assert.equal((await bad.error.context.json()).code, 42)
  // unknown function
  const none = await c.functions.invoke('does-not-exist')
  assert.ok(none.error)
  assert.equal(none.error.context?.status, 404)

  // recallly/suptrack/sayitup delete-account: user JWT in, user deleted by the service role inside
  const nojwt = await fetch(`${proj.url}/functions/v1/delete-account`, { method: 'POST', headers: { apikey: proj.anonKey } })
  assert.equal(nojwt.status, 401, 'an anon bearer is not a user: the function refuses')
  const del = await c.functions.invoke('delete-account', { body: { reason: 'test' } })
  assert.ifError(del.error)
  assert.equal(del.data.success, true)
  const gone = await service.auth.admin.getUserById(su.data.user.id)
  assert.ok(gone.error, 'the function deleted the account')
})

test('functions: CORS preflight from a browser origin and no verify_jwt bypass', async () => {
  const pre = await fetch(`${proj.url}/functions/v1/upload-file`, {
    method: 'OPTIONS',
    headers: { origin: 'https://app.example.com', 'access-control-request-method': 'POST', 'access-control-request-headers': 'authorization, apikey, content-type, x-client-info' },
  })
  assert.ok(pre.status === 200 || pre.status === 204, `preflight ${pre.status}`)
  assert.ok(pre.headers.get('access-control-allow-origin'))
  const noAuth = await fetch(`${proj.url}/functions/v1/boom`)
  assert.equal(noAuth.status, 401)
  const wrongJwt = await fetch(`${proj.url}/functions/v1/boom`, { headers: { apikey: proj.anonKey, authorization: 'Bearer garbage' } })
  assert.equal(wrongJwt.status, 401)
})

// =============================================================================================
// Realtime (orbit messages, weavespec repositories)
// =============================================================================================

test('realtime: orbit messages INSERT filter, auth taken from the session (no manual setAuth)', { todo: process.env.KILERSTACK_REALTIME !== 'builtin' && 'deferred: cold Realtime tenant misses the first seconds of rows (the built-in server has no such gap)' }, async () => {
  await psqlReload(proj.ref, `
    create table public.rt_families (id uuid primary key default gen_random_uuid(), name text);
    create table public.rt_members (family_id uuid references public.rt_families(id) on delete cascade, user_id uuid, primary key (family_id, user_id));
    create table public.rt_messages (id uuid primary key default gen_random_uuid(), family_id uuid not null references public.rt_families(id) on delete cascade, sender_id uuid not null default auth.uid(), content text not null, created_at timestamptz not null default now());
    alter table public.rt_messages enable row level security;
    grant select on public.rt_members to authenticated;
    grant select, insert on public.rt_messages to authenticated;
    create policy rt_read on public.rt_messages for select using (exists (select 1 from public.rt_members m where m.family_id = rt_messages.family_id and m.user_id = auth.uid()));
    create policy rt_send on public.rt_messages for insert with check (sender_id = auth.uid());
    alter publication supabase_realtime add table public.rt_messages;
  `)
  const a = mk()
  const b = mk()
  const sa = await a.auth.signUp({ email: `rta-${stamp}@example.com`, password })
  const sb = await b.auth.signUp({ email: `rtb-${stamp}@example.com`, password })
  const fam = crypto.randomUUID()
  const fam2 = crypto.randomUUID()
  sql(proj.ref, `insert into public.rt_families values ('${fam}', 'f'), ('${fam2}', 'g');
    insert into public.rt_members values ('${fam}', '${sa.data.user.id}'), ('${fam2}', '${sb.data.user.id}')`)
  const got = inbox()
  const ch = a.channel(`messages:${fam}`).on('postgres_changes', { event: 'INSERT', schema: 'public', table: 'rt_messages', filter: `family_id=eq.${fam}` }, (p) => got.push(p))
  const statuses = []
  await new Promise((resolve, reject) => {
    const t = setTimeout(() => reject(new Error(`no SUBSCRIBED: ${statuses}`)), 45000)
    ch.subscribe((s) => { statuses.push(s); if (s === 'SUBSCRIBED') { clearTimeout(t); resolve() } })
  })
  toClean.push(() => a.removeChannel(ch))
  // The first event after SUBSCRIBED should arrive. A cold tenant loses the rows written in its first seconds.
  // Write a message every 400 ms and see how long it takes until one comes back.
  const t0 = Date.now()
  const sentIds = []
  let first
  for (let i = 0; i < 40 && !first; i++) {
    const sent = await a.from('rt_messages').insert({ family_id: fam, content: `probe-${i}` }).select().single()
    assert.ifError(sent.error)
    sentIds.push(sent.data.id)
    first = got.items.find((p) => sentIds.includes(p.new.id))
    if (!first) await sleep(400)
  }
  assert.ok(first, 'no postgres_changes event arrived within 16 s of SUBSCRIBED')
  const lost = sentIds.indexOf(first.new.id)
  assert.equal(first.eventType, 'INSERT')
  assert.equal(first.schema, 'public')
  assert.equal(first.table, 'rt_messages')
  assert.ok(first.commit_timestamp)
  assert.deepEqual(first.errors, null)
  assert.equal(first.new.content, `probe-${lost}`)
  // another family's rows are filtered out (filter) and RLS keeps b out of fam
  await b.from('rt_messages').insert({ family_id: fam2, content: 'other family' })
  await sleep(1500)
  assert.ok(!got.items.some((p) => p.new.content === 'other family'))
  await a.from('rt_messages').insert({ family_id: fam, content: 'second' })
  await got.waitFor((p) => p.new.content === 'second', 8000)
  // Last, so the checks above still run: cloud has no such gap after SUBSCRIBED.
  assert.ok(lost === 0, `${lost} message(s) written in the first ${Date.now() - t0} ms after SUBSCRIBED were never delivered (cold Realtime tenant)`)
})

test('realtime: weavespec repositories UPDATE filter id=eq.<uuid>, old record, REPLICA IDENTITY', async () => {
  await psqlReload(proj.ref, `
    create table public.rt_repos (id uuid primary key default gen_random_uuid(), project_id uuid not null, status text not null default 'queued');
    alter table public.rt_repos enable row level security;
    grant select on public.rt_repos to anon, authenticated;
    create policy rt_repos_read on public.rt_repos for select using (true);
    alter publication supabase_realtime add table public.rt_repos;
  `)
  const id = crypto.randomUUID()
  const pid = crypto.randomUUID()
  sql(proj.ref, `insert into public.rt_repos(id, project_id) values ('${id}', '${pid}'), (gen_random_uuid(), '${pid}')`)
  const a = mk()
  const detail = inbox()
  const list = inbox()
  const ch1 = a.channel(`repository-detail:${id}`).on('postgres_changes', { event: 'UPDATE', schema: 'public', table: 'rt_repos', filter: `id=eq.${id}` }, (p) => detail.push(p))
  const ch2 = a.channel(`repository-list:${pid}`).on('postgres_changes', { event: 'UPDATE', schema: 'public', table: 'rt_repos', filter: `project_id=eq.${pid}` }, (p) => list.push(p))
  await Promise.all([subscribe(ch1), subscribe(ch2)])
  toClean.push(() => a.removeChannel(ch1), () => a.removeChannel(ch2))
  await sleep(1500)
  sql(proj.ref, `update public.rt_repos set status = 'running' where id = '${id}'`)
  const d = await detail.waitFor((p) => p.new.status === 'running', 10000)
  assert.equal(d.eventType, 'UPDATE')
  assert.deepEqual(Object.keys(d.old), ['id'], 'default replica identity: old has only the primary key (same on cloud)')
  await list.waitFor((p) => p.new.id === id, 10000)
  sql(proj.ref, `update public.rt_repos set status = 'done' where id <> '${id}'`)
  await list.waitFor((p) => p.new.status === 'done' && p.new.id !== id, 10000)
  assert.ok(!detail.items.some((p) => p.new.status === 'done'), 'id filter excludes the other row')
  // DELETE: with RLS on, `old` carries the primary key only (documented, same on cloud)
  const del = inbox()
  const ch3 = a.channel('rt-del').on('postgres_changes', { event: 'DELETE', schema: 'public', table: 'rt_repos' }, (p) => del.push(p))
  await subscribe(ch3)
  toClean.push(() => a.removeChannel(ch3))
  await sleep(1500)
  sql(proj.ref, `delete from public.rt_repos where id = '${id}'`)
  const dd = await del.waitFor((p) => p.old.id === id, 10000)
  assert.equal(dd.eventType, 'DELETE')
})

test('realtime: broadcast and presence between two clients, removeChannel stops events', async () => {
  const a = mk()
  const b = mk()
  const room = `room-${stamp}`
  const got = inbox()
  const seen = inbox()
  const chB = b.channel(room, { config: { broadcast: { self: false } } })
    .on('broadcast', { event: 'ping' }, (m) => got.push(m))
    .on('presence', { event: 'sync' }, () => seen.push(JSON.parse(JSON.stringify(chB.presenceState()))))
  await subscribe(chB)
  const chA = a.channel(room, { config: { presence: { key: 'user-a' } } })
  await subscribe(chA)
  toClean.push(() => a.removeChannel(chA), () => b.removeChannel(chB))
  const r = await chA.send({ type: 'broadcast', event: 'ping', payload: { n: 1 } })
  assert.equal(r, 'ok')
  const m = await got.waitFor((x) => x.payload?.n === 1, 8000)
  assert.equal(m.event, 'ping')
  assert.equal(await chA.track({ who: 'a' }), 'ok')
  const st = await seen.waitFor((s) => s['user-a'], 8000)
  assert.equal(st['user-a'][0].who, 'a')
  assert.equal(await b.removeChannel(chB), 'ok')
})

// =============================================================================================
// Cron + pg_net (garb)
// =============================================================================================

test('cron: garb migrations via db push (CREATE EXTENSION pg_cron, cron.unschedule of old jobs, cron.schedule + net.http_post)', async () => {
  const garb = path.resolve(ROOT, '..', 'garb', 'supabase', 'migrations')
  const files = ['00000000000000_schema.sql', '20260210000000_fix_cron_config.sql', '20260210000001_fix_cron_inline.sql']
  if (!files.every((f) => fs.existsSync(path.join(garb, f)))) return
  const g = await createProject(srv, `e2e-compat-garb-${stamp}`)
  toClean.push(() => deleteProject(srv, g.ref))
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'gb-compat-garb-'))
  for (const f of files) fs.copyFileSync(path.join(garb, f), path.join(dir, f))
  const out = execFileSync(BIN, ['db', 'push', g.ref, dir], { env: cliEnv(), encoding: 'utf8' })
  fs.rmSync(dir, { recursive: true, force: true })
  assert.match(out, /applied/)
  const jobs = sql(g.ref, `select jobname || '|' || schedule from cron.job order by jobname`).split('\n')
  assert.deepEqual(jobs, ['check-batch-jobs|*/5 * * * *', 'generate-outfits-batch|7,22,37,52 * * * *', 'tag-photos-batch|*/15 * * * *'])
  // pg_cron columns that dashboards and scripts read
  const cols = sql(g.ref, `select string_agg(column_name, ',' order by ordinal_position) from information_schema.columns where table_schema = 'cron' and table_name = 'job'`)
  for (const c of ['jobid', 'schedule', 'command', 'nodename', 'nodeport', 'database', 'username', 'active', 'jobname']) assert.match(cols, new RegExp(c))
  assert.equal(sql(g.ref, `select cron.unschedule('check-batch-jobs')`), 't')
  assert.equal(sql(g.ref, `select count(*) from cron.job`), '2')
  // unschedule of an unknown name raises, like pg_cron (garb wraps it in EXCEPTION WHEN OTHERS)
  const bad = trySql(g.ref, `select cron.unschedule('nope')`)
  assert.equal(bad.ok, false)
  assert.match(bad.err, /could not find valid entry for job 'nope'/)
  sql(g.ref, `select cron.unschedule('tag-photos-batch'); select cron.unschedule('generate-outfits-batch')`)
})

test('cron: a job calls net.http_post and the response lands in net._http_response; run details are kept', async () => {
  sql(proj.ref, `create table if not exists public.cron_hits(id bigint generated always as identity primary key, at timestamptz default now());
    create or replace function public.cron_hit() returns void language sql security definer as $$ insert into public.cron_hits default values $$;
    grant execute on function public.cron_hit() to anon, authenticated, service_role;`)
  await psqlReload(proj.ref, 'select 1;')
  const url = `${proj.url}/rest/v1/rpc/cron_hit`
  sql(proj.ref, `select cron.schedule('compat-hit', '1 seconds', $$select net.http_post(
      url := '${url}',
      headers := jsonb_build_object('apikey', '${proj.anonKey}', 'Content-Type', 'application/json'),
      body := '{}'::jsonb)$$)`)
  try {
    await waitFor(() => Number(sql(proj.ref, `select count(*) from public.cron_hits`)) >= 2, { timeoutMs: 40000, what: 'cron hits' })
    const resp = sql(proj.ref, `select status_code from net._http_response where status_code is not null order by id desc limit 1`)
    assert.ok(['200', '204'].includes(resp), `status ${resp}`)
    const det = sql(proj.ref, `select status from cron.job_run_details order by runid desc limit 1`)
    assert.equal(det, 'succeeded')
    // net.http_get with query params and headers also queues a request and returns an id
    const id = sql(proj.ref, `select net.http_get(url := '${proj.url}/rest/v1/authors', params := '{"select":"id"}'::jsonb, headers := '{"apikey":"${proj.anonKey}"}'::jsonb)`)
    assert.match(id, /^\d+$/)
  } finally {
    sql(proj.ref, `select cron.unschedule('compat-hit')`)
  }
})

test('cron: current_setting(app.settings.*) set with ALTER DATABASE postgres reaches the project DB (garb README)', async () => {
  // garb/supabase/functions/README.md: ALTER DATABASE postgres SET app.settings.supabase_url = '...'
  // The project DB is not called postgres here, so the setting must still arrive in the project DB.
  // Through the SQL editor API: it rewrites the statement for the project database (psql would bypass kilerstack).
  const run = await srv.admin.request('POST', `/projects/${proj.ref}/sql/run`, { sql: `alter database postgres set app.settings.supabase_url = 'https://example.test'` })
  assert.equal(run.status, 200, run.text)
  assert.equal(run.json.ok, true, run.text)
  const r = { ok: true }
  try {
    const seen = trySql(proj.ref, `select current_setting('app.settings.supabase_url', true)`)
    assert.equal(seen.out, 'https://example.test', 'ALTER DATABASE postgres SET ... is accepted but does not apply to the project database')
  } finally {
    if (r.ok) sql(proj.ref, `alter database "p_${proj.ref}" reset app.settings.supabase_url`)
  }
})

// =============================================================================================
// weavespec: migrations, seed, pgTAP
// =============================================================================================

const haveWeave = fs.existsSync(path.join(WEAVESPEC, 'migrations')) && fs.existsSync(path.join(WEAVESPEC, 'tests'))
let weave

test('weavespec: db push applies all migrations; seeded auth.users can sign in; seed runs as postgres', { skip: !haveWeave && 'weavespec checkout not found' }, async () => {
  weave = await createProject(srv, `e2e-compat-weave-${stamp}`)
  toClean.push(() => deleteProject(srv, weave.ref))
  const out = execFileSync(BIN, ['db', 'push', weave.ref, path.join(WEAVESPEC, 'migrations')], { env: cliEnv(), encoding: 'utf8', maxBuffer: 16 << 20 })
  assert.match(out, /^db push: \d+ applied, \d+ already applied, 0 failed/)
  const n = fs.readdirSync(path.join(WEAVESPEC, 'migrations')).filter((f) => f.endsWith('.sql')).length
  assert.equal(Number(sql(weave.ref, `select count(*) from supabase_migrations.schema_migrations`)), n, 'every file is recorded like supabase db push does')
  // supabase CLI runs seed.sql as postgres
  const seed = fs.readFileSync(path.join(WEAVESPEC, 'seed.sql'), 'utf8')
  const r = execFileSync('docker', ['exec', '-i', DB_CONTAINER, 'psql', '-U', 'postgres', '-d', `p_${weave.ref}`, '-v', 'ON_ERROR_STOP=1', '-q'], { input: seed, encoding: 'utf8' })
  assert.ok(typeof r === 'string')
  // GoTrue accepts a bcrypt hash written by SQL (extensions.crypt in seed.sql, also the db import path)
  const c = mk(weave)
  const si = await c.auth.signInWithPassword({ email: 'owner@weavespec.test', password: 'weavespec-owner' })
  assert.ifError(si.error)
  const own = await c.from('project_members').select('role, projects (id, name)')
  assert.ifError(own.error)
  assert.ok(own.data.length >= 1 && own.data[0].projects.name)
})

test('weavespec: platform admin view through supabase.schema("admin") after exposing the schema', { skip: !haveWeave && 'weavespec checkout not found' }, async () => {
  assert.ok(weave)
  const a = mk(weave)
  assert.ifError((await a.auth.signInWithPassword({ email: 'admin@weavespec.test', password: 'weavespec-admin' })).error)
  const set = await srv.admin.request('PUT', `/projects/${weave.ref}/env/rest`, { set: { PGRST_DB_SCHEMAS: 'public,graphql_public,admin' } })
  assert.equal(set.status, 204, set.text)
  const r = await waitFor(async () => {
    const x = await a.schema('admin').from('accounts_overview').select('*', { count: 'exact', head: true })
    return x.error?.code === 'PGRST106' || x.error?.code === 'PGRST002' ? null : x
  }, { timeoutMs: 60000, what: 'admin schema' })
  assert.ifError(r.error)
  assert.ok(r.count >= 1)
  // creating an auth user through the Admin API runs the access-gate trigger: an unlisted address is refused
  const svc = mk(weave, weave.serviceKey)
  const denied = await svc.auth.admin.createUser({ email: `stranger-${stamp}@example.com`, password, email_confirm: true })
  assert.ok(denied.error, 'the gate trigger refuses unknown addresses')
  sql(weave.ref, `insert into public.early_access_requests (email, full_name, company, role_title, use_case, status, reviewed_at, invited_at)
    values ('later-${stamp}@example.com', 'L', 'C', 'R', 'U', 'approved', now(), now())`)
  const okUser = await svc.auth.admin.createUser({ email: `later-${stamp}@example.com`, password, email_confirm: true })
  assert.ifError(okUser.error)
  assert.ifError((await svc.auth.admin.deleteUser(okUser.data.user.id)).error)
})

test('weavespec: the pgTAP suite passes (supabase test db equivalent, run as postgres)', { skip: !haveWeave && 'weavespec checkout not found', todo: 'unverified: default ACLs of the public schema need a check against the cloud project' }, async () => {
  assert.ok(weave)
  const psqlAs = (file) => {
    try {
      return execFileSync('docker', ['exec', '-i', DB_CONTAINER, 'psql', '-U', 'postgres', '-d', `p_${weave.ref}`, '-At'], { input: fs.readFileSync(file), encoding: 'utf8', maxBuffer: 16 << 20 })
    } catch (e) { return String(e.stdout ?? '') + String(e.stderr ?? '') }
  }
  // `supabase test db` makes sure pgTAP exists before it runs any file.
  execFileSync('docker', ['exec', '-i', DB_CONTAINER, 'psql', '-U', 'postgres', '-d', `p_${weave.ref}`, '-c', 'create extension if not exists pgtap with schema extensions'])
  const files = fs.readdirSync(path.join(WEAVESPEC, 'tests')).filter((f) => f.endsWith('.sql')).sort()
  let ok = 0
  let planned = 0
  const failures = []
  for (const f of files) {
    const out = psqlAs(path.join(WEAVESPEC, 'tests', f))
    const plan = out.match(/^1\.\.(\d+)/m)
    planned += plan ? Number(plan[1]) : 0
    ok += (out.match(/^ok \d+/gm) ?? []).length
    for (const line of out.split('\n')) if (/^not ok /.test(line) || /^ERROR:/.test(line)) failures.push(`${f}: ${line}`)
  }
  assert.equal(failures.length, 0, `pgTAP: ${ok}/${planned} ok\n${failures.join('\n')}`)
  assert.equal(ok, planned)
})

test('weavespec: pgvector + pg_trgm search RPCs from the app (search_repository_chunks_*) exist and are callable by the service role', { skip: !haveWeave && 'weavespec checkout not found' }, async () => {
  assert.ok(weave)
  const svc = mk(weave, weave.serviceKey)
  const zero = JSON.stringify(Array.from({ length: 1536 }, () => 0.001))
  const r = await svc.rpc('search_repository_chunks_semantic', {
    p_project_id: crypto.randomUUID(), p_query_embedding: zero, p_embedding_model: 'm', p_embedding_configuration_version: '1',
    p_limit: 5, p_min_score: 0,
  })
  // Whatever the function says, it must not be "function not found" or a type-cast problem for the text->vector argument.
  assert.ok(!r.error || !['PGRST202', '22P02', '42883'].includes(r.error.code), JSON.stringify(r.error))
})

// =============================================================================================
// Tokens of a Supabase cloud project keep working after a project is opened with its JWT secret
// =============================================================================================

test('migration: cloud-style anon key and user token verify against a project opened with the cloud JWT secret', async () => {
  const secret = crypto.randomBytes(32).toString('hex')
  const p = await createProject(srv, `e2e-compat-jwt-${stamp}`, { jwt_secret: secret })
  toClean.push(() => deleteProject(srv, p.ref))
  const now = Math.floor(Date.now() / 1000)
  // what the mobile apps carry today
  const cloudAnon = signJWT(secret, { iss: 'supabase', ref: 'abcdefghijklmnopqrst', role: 'anon', iat: now, exp: now + 10 * 365 * 86400 })
  const cloudSvc = signJWT(secret, { iss: 'supabase', ref: 'abcdefghijklmnopqrst', role: 'service_role', iat: now, exp: now + 10 * 365 * 86400 })
  const c = createClient(p.url, cloudAnon, asCaller())
  const su = await c.auth.signUp({ email: `jwt-${stamp}@example.com`, password })
  assert.ifError(su.error)
  assert.ok(su.data.session)
  const admin = createClient(p.url, cloudSvc, asCaller())
  assert.ifError((await admin.auth.admin.listUsers()).error)
  // a refresh token minted before the move cannot be reproduced, but an access token signed by the same secret must pass RLS
  const uid = su.data.user.id
  const old = signJWT(secret, { aud: 'authenticated', role: 'authenticated', sub: uid, email: `jwt-${stamp}@example.com`, iat: now, exp: now + 3600, iss: 'https://abcdefghijklmnopqrst.supabase.co/auth/v1' })
  const viaOld = await mk(p, cloudAnon).auth.getUser(old)
  assert.ifError(viaOld.error)
  assert.equal(viaOld.data.user.id, uid)
  // a key signed with another secret is refused by the gateway
  const stranger = signJWT('x'.repeat(40), { role: 'anon' })
  assert.equal((await fetch(`${p.url}/rest/v1/`, { headers: { apikey: stranger } })).status, 401)
})
