// The panel page "Jobs" of the jobs plugin (a ui function: only the panel calls it, never a client).
// Stats, tabs by status with a paged table (details, retry, cancel; bulk retry and cancel), and the queues
// with in-place edits and a form to add one.
import {
  alert, answer, field, form, handler, json, modal, page, section, stats, table, tabs, toast,
  type Answer, type Block, type Context, type Sql, type Tone, type Values,
} from './ui.ts'

const PAGE_SIZE = 25
const NAME = /^[a-z][a-z0-9_.-]{0,62}$/
const TARGET = /^(\/functions\/v1\/[a-z0-9][a-z0-9_-]{0,63}|https?:\/\/[^\s/?#]+(\/\S*)?)$/
const FILTERS: Record<string, { label: string; where: string }> = {
  queued: { label: 'Queued', where: "status = 'queued' and attempts = 0" },
  retrying: { label: 'Retrying', where: "status = 'queued' and attempts > 0" },
  running: { label: 'Running', where: "status = 'running'" },
  dead: { label: 'Dead', where: "status = 'dead'" },
  done: { label: 'Done', where: "status = 'done'" },
  cancelled: { label: 'Cancelled', where: "status = 'cancelled'" },
  all: { label: 'All', where: 'true' },
}
const TONE: Record<string, Tone> = { queued: 'info', running: 'warn', done: 'ok', dead: 'danger', cancelled: 'default' }

interface State { tab: string; page: number }
type Extra = Omit<Answer, 'ui' | 'blocks'>

const idList = (v: unknown): number[] =>
  (Array.isArray(v) ? v : [v]).map(Number).filter((n) => Number.isSafeInteger(n) && n > 0).slice(0, 500)

function queueForm(v: Values = {}): Block {
  return form('queue', 'save_queue', [
    field.text('name', 'Name', { required: true, max_length: 63, placeholder: 'emails', default: v.name }),
    field.text('target', 'Target', {
      max_length: 2000, default: v.target,
      help: 'Empty: a pull queue (consumers call claim). /functions/v1/<name> for a function of this project, or an http(s) URL on the net: list.',
    }),
    field.number('max_attempts', 'Max attempts', { min: 1, max: 50, step: 1, default: v.max_attempts ?? 5 }),
    field.number('backoff_seconds', 'Backoff (seconds)', { min: 1, max: 86400, step: 1, default: v.backoff_seconds ?? 30, help: 'Doubles after each failed run, at most a day.' }),
    field.number('timeout_seconds', 'Timeout (seconds)', { min: 1, max: 60, step: 1, default: v.timeout_seconds ?? 30 }),
  ], { submit: 'Save queue' })
}

async function draw(db: Sql, st: State, keep: Values = {}, detail?: Record<string, unknown>): Promise<Block[]> {
  const f = FILTERS[st.tab] ?? FILTERS.queued
  const [c] = await db`select count(*) filter (where status = 'queued' and attempts = 0)::int as queued,
      count(*) filter (where status = 'queued' and attempts > 0)::int as retrying, count(*) filter (where status = 'running')::int as running,
      count(*) filter (where status = 'dead')::int as dead,
      count(*) filter (where status = 'done' and finished_at > now() - interval '1 day')::int as done
    from plugin_jobs.jobs`
  const [{ total }] = await db.unsafe(`select count(*)::int as total from plugin_jobs.jobs where ${f.where}`)
  const rows = await db.unsafe(`select id, queue, status, attempts, max_attempts, run_at, last_error, created_at from plugin_jobs.jobs
    where ${f.where} order by id desc limit $1 offset $2`, [PAGE_SIZE, (st.page - 1) * PAGE_SIZE])
  const queues = await db`select q.name, q.target, q.max_attempts, q.backoff_seconds, q.timeout_seconds, q.paused,
      (select count(*)::int from plugin_jobs.jobs j where j.queue = q.name and j.status in ('queued', 'running')) as open
    from plugin_jobs.queues q order by q.name`
  const list = table([
    { key: 'id', label: 'Job', type: 'number' }, { key: 'queue', label: 'Queue', type: 'code' }, { key: 'status', label: 'Status', type: 'badge' },
    { key: 'attempts', label: 'Attempts', type: 'number' }, { key: 'run_at', label: 'Run at', type: 'date' }, { key: 'last_error', label: 'Last error' },
  ], rows.map((r) => ({
    ...r, id: Number(r.id), attempts: `${r.attempts}/${r.max_attempts}`, status: { text: String(r.status), tone: TONE[String(r.status)] ?? 'default' },
  })), {
    id: 'jobs', empty: `No ${f.label.toLowerCase()} jobs.`, selectable: true,
    paging: { page: st.page, page_size: PAGE_SIZE, total, action: 'page' },
    row_actions: [
      { label: 'Details', action: 'detail' },
      { label: 'Retry now', action: 'retry', tone: 'primary' },
      { label: 'Cancel', action: 'cancel', tone: 'danger', confirm: 'Cancel this job? It does not run again unless you retry it.' },
    ],
    bulk_actions: [
      { label: 'Retry selected', action: 'retry_many' },
      { label: 'Cancel selected', action: 'cancel_many', tone: 'danger', confirm: 'Cancel the selected jobs?' },
    ],
  })
  const blocks: Block[] = []
  if (!Deno.env.get('PLUGIN_JOBS_SIGNING_SECRET')) {
    blocks.push(alert('Set the secret SIGNING_SECRET (Settings > Secrets): the worker sends no job to a target until then. Pull queues work without it.', 'warn', { title: 'No signing secret' }))
  }
  blocks.push(
    stats([
      { label: 'Queued', value: c.queued, tone: 'info' }, { label: 'Retrying', value: c.retrying, tone: c.retrying ? 'warn' : 'default' },
      { label: 'Running', value: c.running }, { label: 'Dead', value: c.dead, tone: c.dead ? 'danger' : 'default' },
      { label: 'Done (24 h)', value: c.done, tone: 'ok' },
    ]),
    tabs('status', Object.entries(FILTERS).map(([id, x]) => ({ id, label: x.label, blocks: id === st.tab ? [list] : [] })),
      { active: FILTERS[st.tab] ? st.tab : 'queued', action: 'tab' }),
    section('Queues', [
      table([
        { key: 'name', label: 'Queue', type: 'code' }, { key: 'target', label: 'Target', editable: true, editor: 'text' },
        { key: 'max_attempts', label: 'Max attempts', type: 'number', editable: true, editor: 'number', min: 1, max: 50, step: 1 },
        { key: 'backoff_seconds', label: 'Backoff (s)', type: 'number', editable: true, editor: 'number', min: 1, max: 86400, step: 1 },
        { key: 'paused', label: 'Paused', type: 'boolean', editable: true, editor: 'toggle' }, { key: 'open', label: 'Open jobs', type: 'number' },
      ], queues.map((q) => ({ ...q, id: q.name })), { id: 'queues', edit_action: 'edit_queue', empty: 'No queue yet: enqueue a job or add one below.' }),
      queueForm(keep),
    ], { description: 'A queue without a target is a pull queue. A paused queue keeps its jobs and runs none.' }),
  )
  if (detail) blocks.push(modal('detail', `Job ${detail.id}`, [json(detail, { title: 'Job' })], { open: true }))
  return [page('Jobs', blocks, { description: 'Jobs retry with a doubling backoff; a job out of attempts is dead until you retry it.' })]
}

async function saveQueue(db: Sql, v: Values): Promise<{ errors?: Record<string, string>; text?: string }> {
  const errors: Record<string, string> = {}
  const name = String(v.name ?? '').trim()
  if (!NAME.test(name)) errors.name = 'Use a-z, 0-9, _, . and -, starting with a letter (at most 63).'
  const target = String(v.target ?? '').trim()
  if (target && !TARGET.test(target)) errors.target = 'Use /functions/v1/<name> or an http(s) URL.'
  const num = (k: string, min: number, max: number, def: number) => {
    const n = v[k] === null || v[k] === undefined || v[k] === '' ? def : Number(v[k])
    if (!Number.isInteger(n) || n < min || n > max) errors[k] = `Use a whole number from ${min} to ${max}.`
    return n
  }
  const max = num('max_attempts', 1, 50, 5), backoff = num('backoff_seconds', 1, 86400, 30), timeout = num('timeout_seconds', 1, 60, 30)
  if (Object.keys(errors).length) return { errors }
  await db`insert into plugin_jobs.queues (name, target, max_attempts, backoff_seconds, timeout_seconds)
    values (${name}, ${target}, ${max}, ${backoff}, ${timeout})
    on conflict (name) do update set target = excluded.target, max_attempts = excluded.max_attempts,
      backoff_seconds = excluded.backoff_seconds, timeout_seconds = excluded.timeout_seconds, updated_at = now()`
  return { text: `Saved queue ${name}` }
}

async function editQueue(db: Sql, v: Values): Promise<Extra> {
  const name = String(v.id ?? '')
  const col = String(v.column ?? '')
  let r
  if (col === 'target') {
    const t = String(v.value ?? '').trim()
    if (t && !TARGET.test(t)) return { toast: toast('Target: use /functions/v1/<name> or an http(s) URL.', 'danger') }
    r = await db`update plugin_jobs.queues set target = ${t}, updated_at = now() where name = ${name}`
  } else if (col === 'max_attempts' || col === 'backoff_seconds') {
    const n = Number(v.value), max = col === 'max_attempts' ? 50 : 86400
    if (!Number.isInteger(n) || n < 1 || n > max) return { toast: toast(`${col}: use a whole number from 1 to ${max}.`, 'danger') }
    r = col === 'max_attempts'
      ? await db`update plugin_jobs.queues set max_attempts = ${n}, updated_at = now() where name = ${name}`
      : await db`update plugin_jobs.queues set backoff_seconds = ${n}, updated_at = now() where name = ${name}`
  } else if (col === 'paused') {
    r = await db`update plugin_jobs.queues set paused = ${v.value === true}, updated_at = now() where name = ${name}`
  } else {
    return { toast: toast('This column cannot be changed.', 'danger') }
  }
  return { toast: r.count ? toast(`Saved ${name}`) : toast('No such queue.', 'warn') }
}

// retry puts dead, cancelled or waiting jobs back to run now; a dead job gets its attempts again.
const retry = (db: Sql, ids: number[]) => db`update plugin_jobs.jobs set status = 'queued', run_at = now(), locked_until = null,
    attempts = case when status in ('dead', 'cancelled') then 0 else attempts end, finished_at = null, updated_at = now()
  where id = any(${ids}) and status in ('queued', 'dead', 'cancelled')`
const cancel = (db: Sql, ids: number[]) => db`update plugin_jobs.jobs set status = 'cancelled', locked_until = null, finished_at = now(), updated_at = now()
  where id = any(${ids}) and status in ('queued', 'running')`

handler<State>(async (ctx: Context<State>) => {
  const { action, values: v, db } = ctx
  const st: State = { tab: ctx.state?.tab ?? 'queued', page: Math.max(1, ctx.state?.page ?? 1) }
  let extra: Extra = {}
  let keep: Values = {}
  let detail: Record<string, unknown> | undefined
  switch (action) {
    case 'tab':
      if (typeof v.tab === 'string' && v.tab in FILTERS) st.tab = v.tab
      st.page = 1
      break
    case 'page':
      st.page = Math.max(1, Number(v.page) || 1)
      break
    case 'detail': {
      const [id] = idList(v.id)
      const [r] = id ? await db`select * from plugin_jobs.jobs where id = ${id}` : []
      if (r) detail = { ...r, id: Number(r.id) }
      else extra = { toast: toast('No such job.', 'warn') }
      break
    }
    case 'retry':
    case 'retry_many': {
      const r = await retry(db, idList(action === 'retry' ? v.id : v.ids))
      extra = { toast: r.count ? toast(`${r.count} job(s) will run now`) : toast('Only queued, dead or cancelled jobs can be retried.', 'warn') }
      break
    }
    case 'cancel':
    case 'cancel_many': {
      const r = await cancel(db, idList(action === 'cancel' ? v.id : v.ids))
      extra = { toast: r.count ? toast(`Cancelled ${r.count} job(s)`) : toast('Only queued or running jobs can be cancelled.', 'warn') }
      break
    }
    case 'save_queue': {
      const r = await saveQueue(db, v)
      if (r.errors) return answer(await draw(db, st, v), { errors: r.errors, state: st })
      extra = { toast: toast(r.text!) }
      break
    }
    case 'edit_queue':
      extra = await editQueue(db, v)
      keep = {}
      break
  }
  return answer(await draw(db, st, keep, detail), { ...extra, state: st })
})
