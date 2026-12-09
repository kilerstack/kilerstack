// Cron + pg_net acceptance test. It follows the garb pattern: cron.schedule runs a job that calls
// net.http_post, and the request reaches a function of the project (here a PostgREST RPC through the
// gateway). Real supabase-js reads the result; the job and the request log come from SQL and the admin API.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject, psql, psqlReload } from './helpers/server.mjs'
import { ORIGIN } from './helpers/env.mjs'

// Jobs may run 6 s at most in this test (only when this file starts the server).
process.env.KILERSTACK_CRON_JOB_TIMEOUT ??= '6s'

const opts = { auth: { persistSession: false, autoRefreshToken: false } }
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const stamp = Date.now()

let srv, proj, service

async function waitFor(fn, { timeoutMs = 30000, everyMs = 500, what = 'condition' } = {}) {
  const end = Date.now() + timeoutMs
  let last
  while (Date.now() < end) {
    last = await fn()
    if (last) return last
    await sleep(everyMs)
  }
  throw new Error(`timed out waiting for ${what}`)
}

const hits = async () => {
  const { count, error } = await service.from('cron_hits').select('*', { count: 'exact', head: true })
  assert.equal(error, null, error?.message)
  return count
}
const sql = (q) => psql(proj.ref, q).trim()
const num = (q) => Number(sql(q))

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-cron-${stamp}`)
  service = createClient(proj.url, proj.serviceKey, opts)
  // The "test function": an RPC that records every call.
  await psqlReload(proj.ref, `
    create table public.cron_hits (id bigint generated always as identity primary key, at timestamptz not null default now());
    grant select on public.cron_hits to service_role;
    create function public.cron_hit() returns void language sql security definer as $$ insert into public.cron_hits default values $$;
    create function public.cron_slow() returns void language sql security definer as $$ select pg_sleep(3) $$;
    grant execute on function public.cron_hit(), public.cron_slow() to anon, authenticated, service_role;
  `)
})

after(async () => {
  if (srv && proj) {
    // An active job must not block project deletion.
    try { sql(`select cron.schedule('left-over', '1 seconds', 'select 1')`) } catch { /* project may be gone */ }
    await deleteProject(srv, proj.ref)
  }
  if (srv) await srv.stop()
})

test('shim: cron and net have the pg_cron 1.6 and pg_net 0.20 API', () => {
  const funcs = sql(`select n.nspname || '.' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')'
    from pg_proc p join pg_namespace n on n.oid = p.pronamespace
    where n.nspname in ('cron', 'net') and p.proname !~ '^_(valid|check)' order by 1`).split('\n')
  for (const want of [
    'cron.schedule(job_name text, schedule text, command text)',
    'cron.schedule(schedule text, command text)',
    'cron.unschedule(job_id bigint)',
    'cron.unschedule(job_name text)',
    'cron.alter_job(job_id bigint, schedule text, command text, database text, username text, active boolean)',
    'cron.schedule_in_database(job_name text, schedule text, command text, database text, username text, active boolean)',
    'net.http_get(url text, params jsonb, headers jsonb, timeout_milliseconds integer)',
    'net.http_post(url text, body jsonb, params jsonb, headers jsonb, timeout_milliseconds integer)',
    'net.http_delete(url text, params jsonb, headers jsonb, timeout_milliseconds integer, body jsonb)',
    'net.http_collect_response(request_id bigint, async boolean)',
    'net._http_collect_response(request_id bigint, async boolean)',
    'net.wait_until_running()',
    'net.worker_restart()',
  ]) assert.ok(funcs.includes(want), `missing ${want}`)

  const cols = (rel) => sql(`select string_agg(attname || ':' || format_type(atttypid, atttypmod), ',' order by attnum)
    from pg_attribute where attrelid = '${rel}'::regclass and attnum > 0 and not attisdropped`)
  assert.equal(cols('cron.job'),
    'jobid:bigint,schedule:text,command:text,nodename:text,nodeport:integer,database:text,username:text,active:boolean,jobname:text')
  assert.equal(cols('cron.job_run_details'),
    'jobid:bigint,runid:bigint,job_pid:integer,database:text,username:text,command:text,status:text,return_message:text,start_time:timestamp with time zone,end_time:timestamp with time zone')
  assert.equal(cols('net.http_request_queue'),
    'id:bigint,method:net.http_method,url:text,headers:jsonb,body:bytea,timeout_milliseconds:integer')
  assert.equal(cols('net._http_response'),
    'id:bigint,status_code:integer,content_type:text,headers:jsonb,content:text,timed_out:boolean,error_msg:text,created:timestamp with time zone')
})

test('schedule: invalid schedules and unknown jobs are errors like in pg_cron', () => {
  assert.throws(() => psql(proj.ref, `select cron.schedule('bad', '61 * * * *', 'select 1')`), /invalid schedule/)
  assert.throws(() => psql(proj.ref, `select cron.schedule('bad', '0 seconds', 'select 1')`), /invalid schedule/)
  assert.throws(() => psql(proj.ref, `select cron.schedule('bad', 'every day', 'select 1')`), /invalid schedule/)
  assert.throws(() => psql(proj.ref, `select cron.unschedule('does-not-exist')`), /could not find valid entry for job/)
  assert.throws(() => psql(proj.ref, `select cron.unschedule(987654)`), /could not find valid entry for job/)
  // Same name again updates the job and keeps its id.
  const a = num(`select cron.schedule('dup', '*/5 * * * *', 'select 1')`)
  const b = num(`select cron.schedule('dup', '0 3 * * *', 'select 2')`)
  assert.equal(a, b)
  assert.equal(sql(`select schedule || '|' || command from cron.job where jobname = 'dup'`), '0 3 * * *|select 2')
  assert.equal(sql(`select cron.unschedule('dup')`), 't')
})

test('garb pattern: a job posts to a function every 2 seconds and run details say succeeded', async () => {
  const anon = proj.anonKey
  const jobId = num(`select cron.schedule('hit-every-2s', '2 seconds', $job$
    select net.http_post(
      url := '${proj.url}/rest/v1/rpc/cron_hit',
      headers := jsonb_build_object('apikey', '${anon}', 'Content-Type', 'application/json'),
      body := '{}'::jsonb
    );
  $job$)`)
  assert.ok(jobId > 0)

  // The request arrives (read through supabase-js).
  await waitFor(async () => (await hits()) >= 2, { timeoutMs: 40000, what: 'two hits of the cron job' })

  // The job runs as postgres and is recorded as succeeded.
  await waitFor(() => num(`select count(*) from cron.job_run_details where jobid = ${jobId} and status = 'succeeded'`) >= 2,
    { what: 'two succeeded runs' })
  assert.equal(sql(`select distinct username from cron.job_run_details where jobid = ${jobId}`), 'postgres')
  assert.equal(num(`select count(*) from cron.job_run_details where jobid = ${jobId} and status = 'failed'`), 0)
  assert.match(sql(`select return_message from cron.job_run_details where jobid = ${jobId} and status = 'succeeded' limit 1`), /^SELECT 1$/)
  assert.ok(num(`select count(*) from cron.job_run_details where jobid = ${jobId} and end_time >= start_time`) >= 2)

  // pg_net stored the answer of the function.
  await waitFor(() => num(`select count(*) from net._http_response where status_code in (200, 204) and error_msg is null`) >= 1,
    { what: 'a stored http response' })
  assert.equal(num(`select count(*) from net.http_request_queue`) <= 1, true)

  // 2 seconds is the cadence: no more than one run per second on average.
  const first = await hits()
  await sleep(6500)
  const delta = (await hits()) - first
  assert.ok(delta >= 2 && delta <= 5, `expected about 3 hits in 6.5 s, got ${delta}`)
})

test('admin API: job list, last run, next run, run list and request log', async () => {
  const r = await srv.admin.request('GET', `/projects/${proj.ref}/cron/jobs`)
  assert.equal(r.status, 200)
  const job = r.json.jobs.find((j) => j.name === 'hit-every-2s')
  assert.ok(job, JSON.stringify(r.json))
  assert.equal(job.schedule, '2 seconds')
  assert.equal(job.active, true)
  assert.equal(job.username, 'postgres')
  assert.equal(job.last_run.status === 'succeeded' || job.last_run.status === 'running', true)
  assert.ok(Date.parse(job.next_run) > Date.now() - 1000, `next_run ${job.next_run}`)

  const runs = await srv.admin.request('GET', `/projects/${proj.ref}/cron/runs?job_id=${job.id}&status=succeeded&limit=2`)
  assert.equal(runs.status, 200)
  assert.equal(runs.json.runs.length, 2)
  assert.equal(runs.json.runs[0].job_name, 'hit-every-2s')
  assert.ok(runs.json.next_before)
  const page2 = await srv.admin.request('GET', `/projects/${proj.ref}/cron/runs?job_id=${job.id}&before=${runs.json.next_before}&limit=1`)
  assert.ok(page2.json.runs[0].run_id < runs.json.next_before)
  assert.equal((await srv.admin.request('GET', `/projects/${proj.ref}/cron/runs?status=bogus`)).status, 400)

  const net = await srv.admin.request('GET', `/projects/${proj.ref}/net/requests?status=ok&limit=5`)
  assert.equal(net.status, 200)
  assert.ok(net.json.requests.length >= 1)
  const q = net.json.requests[0]
  assert.equal(q.method, 'POST')
  assert.equal(q.url, `${proj.url}/rest/v1/rpc/cron_hit`)
  assert.ok([200, 204].includes(q.status_code))
  assert.equal(q.error_msg, null)

  assert.equal((await srv.admin.request('GET', `/projects/nosuchproject/cron/jobs`)).status, 404)
  assert.equal((await srv.admin.request('GET', `/projects/nosuchproject/net/requests`)).status, 404)
})

test('admin API: switch a job off and on; the runner follows', async () => {
  const jobs = (await srv.admin.request('GET', `/projects/${proj.ref}/cron/jobs`)).json.jobs
  const id = jobs.find((j) => j.name === 'hit-every-2s').id

  const off = await srv.admin.request('PUT', `/projects/${proj.ref}/cron/jobs/${id}`, { active: false })
  assert.equal(off.status, 200)
  assert.equal(sql(`select active from cron.job where jobid = ${id}`), 'f')
  await sleep(3000) // a run that was already due may finish
  const frozen = await hits()
  await sleep(5000)
  assert.equal(await hits(), frozen, 'inactive job must not run')

  const on = await srv.admin.request('PUT', `/projects/${proj.ref}/cron/jobs/${id}`, { active: true })
  assert.equal(on.status, 200)
  await waitFor(async () => (await hits()) > frozen, { what: 'hits after switching the job on' })

  assert.equal((await srv.admin.request('PUT', `/projects/${proj.ref}/cron/jobs/999999`, { active: true })).status, 404)
  assert.equal((await srv.admin.request('PUT', `/projects/${proj.ref}/cron/jobs/${id}`, {})).status, 400)
  assert.equal((await srv.admin.request('PUT', `/projects/${proj.ref}/cron/jobs/abc`, { active: true })).status, 400)
})

test('unschedule stops the job', async () => {
  assert.equal(sql(`select cron.unschedule('hit-every-2s')`), 't')
  await sleep(3000)
  const frozen = await hits()
  await sleep(5000)
  assert.equal(await hits(), frozen, 'unscheduled job must not run')
  assert.equal(num(`select count(*) from cron.job where jobname = 'hit-every-2s'`), 0)
})

test('pg_net refuses internal addresses (SSRF guard)', async () => {
  const gatewayPort = new URL(ORIGIN).port
  const targets = [
    'http://169.254.169.254/latest/meta-data/', // cloud metadata
    'http://10.0.0.1/',
    'http://192.168.1.1:8080/',
    'http://172.17.0.1:2375/', // docker bridge
    'http://[::1]:9/',
    'http://localhost:5432/',
    `http://127.0.0.1:${gatewayPort}/api/admin/info`, // the admin API is not the project's URL
    `http://127.0.0.1:${gatewayPort}/healthz`,
    `http://127.0.0.1:${gatewayPort}/p/otherproject/rest/v1/`, // another project path
    `http://127.0.0.1:${gatewayPort}/p/${proj.ref}/../api/admin/info`,
  ]
  const ids = sql(targets.map((u) => `select net.http_get('${u}', timeout_milliseconds := 3000);`).join('\n')).split('\n').map(Number)
  assert.equal(ids.length, targets.length)
  await waitFor(() => num(`select count(*) from net._http_response where id in (${ids.join(',')})`) === ids.length,
    { what: 'answers for the blocked requests' })
  const rows = sql(`select id || '|' || coalesce(status_code::text, '') || '|' || coalesce(error_msg, '') from net._http_response
    where id in (${ids.join(',')}) order by id`).split('\n')
  rows.forEach((row, i) => {
    const [id, status, msg] = row.split('|')
    assert.equal(Number(id), ids[i])
    assert.equal(status, '', `${targets[i]} must not get a status, got ${status}`)
    assert.match(msg, /not allowed/, `${targets[i]}: ${msg}`)
  })
  // The collect function reports the error like pg_net.
  assert.match(sql(`select (net._http_collect_response(${ids[0]})).message`), /not allowed/)

  // The log lists them for the panel.
  const log = await srv.admin.request('GET', `/projects/${proj.ref}/net/requests?status=error&limit=50`)
  assert.equal(log.status, 200)
  const logged = log.json.requests.map((x) => x.url)
  for (const t of targets) assert.ok(logged.includes(t), `request log misses ${t}`)
  assert.ok(log.json.requests.every((x) => x.error_msg))
})

test('pg_net: the project own URL is allowed, with query params and a timeout', async () => {
  const id = num(`select net.http_get('${proj.url}/rest/v1/cron_hits', params := '{"select":"id","limit":"1"}'::jsonb,
    headers := jsonb_build_object('apikey', '${proj.serviceKey}', 'Authorization', 'Bearer ${proj.serviceKey}'))`)
  await waitFor(() => num(`select count(*) from net._http_response where id = ${id}`) === 1, { what: 'response' })
  assert.equal(sql(`select status_code from net._http_response where id = ${id}`), '200')
  assert.match(sql(`select content from net._http_response where id = ${id}`), /^\[\{"id":\d+\}\]$/)
  assert.match(sql(`select content_type from net._http_response where id = ${id}`), /^application\/json/)
  assert.equal(sql(`select (net._http_collect_response(${id})).status`), 'SUCCESS')

  // A slow answer hits the per-request timeout.
  const slow = num(`select net.http_post('${proj.url}/rest/v1/rpc/cron_slow',
    headers := jsonb_build_object('apikey', '${proj.anonKey}', 'Content-Type', 'application/json'), timeout_milliseconds := 700)`)
  await waitFor(() => num(`select count(*) from net._http_response where id = ${slow}`) === 1, { what: 'timeout response' })
  assert.equal(sql(`select timed_out::text || '|' || error_msg from net._http_response where id = ${slow}`), 'true|Timeout was reached')

  // POST with a content type other than JSON is an error in the SQL function, as in pg_net.
  assert.throws(() => psql(proj.ref, `select net.http_post('http://example.com', '{}'::jsonb, headers := '{"Content-Type":"text/plain"}')`),
    /Content-Type header must be/)
})

test('cron: a failing job is recorded as failed with the error message', async () => {
  const id = num(`select cron.schedule('always-fails', '2 seconds', 'select 1/0')`)
  await waitFor(() => num(`select count(*) from cron.job_run_details where jobid = ${id} and status = 'failed'`) >= 1,
    { what: 'a failed run' })
  assert.equal(sql(`select distinct return_message from cron.job_run_details where jobid = ${id} and status = 'failed'`), 'division by zero')
  sql(`select cron.unschedule(${id})`)
})

test('cron: a job never overlaps itself', async () => {
  const id = num(`select cron.schedule('slow-job', '1 seconds', 'select pg_sleep(4)')`)
  await sleep(8500)
  sql(`select cron.unschedule(${id})`)
  const started = num(`select count(*) from cron.job_run_details where jobid = ${id}`)
  assert.ok(started >= 1 && started <= 3, `a 4 s job on a 1 s schedule must not pile up (got ${started} runs in 8.5 s)`)
  // While one run is in progress its status is running, never two at once.
  await waitFor(() => num(`select count(*) from cron.job_run_details where jobid = ${id} and status = 'running'`) === 0,
    { what: 'running runs to finish', timeoutMs: 15000 })
  assert.equal(num(`select count(*) from cron.job_run_details where jobid = ${id} and status <> 'succeeded'`), 0)
})

test('cron: a multi-statement command runs in one transaction and can use postgres privileges', async () => {
  sql(`create table public.cron_log (n int); grant all on public.cron_log to postgres`)
  const id = num(`select cron.schedule('multi', '2 seconds', $c$ insert into public.cron_log values (1); insert into public.cron_log values (2); select current_user $c$)`)
  await waitFor(() => num(`select count(*) from cron.job_run_details where jobid = ${id} and status = 'succeeded'`) >= 1, { what: 'multi run' })
  sql(`select cron.unschedule(${id})`)
  assert.equal(num(`select count(*) % 2 from public.cron_log`), 0)
  assert.equal(sql(`select distinct return_message from cron.job_run_details where jobid = ${id} and status = 'succeeded'`), 'SELECT 1')
})

test('cron: a job that runs too long is stopped at the time limit', async (t) => {
  if (!srv.started) return t.skip('server was already running; its time limit is the default')
  const id = num(`select cron.schedule('too-long', '2 seconds', 'select pg_sleep(60)')`)
  await waitFor(() => num(`select count(*) from cron.job_run_details where jobid = ${id} and status = 'failed'`) >= 1,
    { timeoutMs: 30000, what: 'the long job to be stopped' })
  sql(`select cron.unschedule(${id})`)
  assert.match(sql(`select return_message from cron.job_run_details where jobid = ${id} and status = 'failed' limit 1`),
    /timed out|statement timeout/)
})
