// The panel page "Requests" of account-deletion (a ui function: only the panel calls it, never a client).
// Stats on top, tabs that filter by status, a paged table with approve / reject / delete now, a detail dialog.
import {
  answer, handler, json, modal, page, stats, table, tabs, toast,
  type Answer, type Block, type Context, type Sql, type Tone,
} from './ui.ts'

const PAGE_SIZE = 25
const FILTERS: Record<string, { label: string; statuses: string[] | null }> = {
  open: { label: 'Open', statuses: ['requested', 'approved', 'failed'] },
  requested: { label: 'Requested', statuses: ['requested'] },
  approved: { label: 'Approved', statuses: ['approved'] },
  failed: { label: 'Failed', statuses: ['failed'] },
  completed: { label: 'Completed', statuses: ['completed'] },
  cancelled: { label: 'Cancelled', statuses: ['cancelled'] },
  all: { label: 'All', statuses: null },
}
const TONE: Record<string, Tone> = { requested: 'info', approved: 'warn', failed: 'danger', completed: 'ok', cancelled: 'default' }

interface State { tab: string; page: number }
type Extra = Omit<Answer, 'ui' | 'blocks'>

async function counts(db: Sql): Promise<{ open: number; due: number; failed: number; completed: number }> {
  const [c] = await db`select
      count(*) filter (where status in ('requested', 'approved'))::int as open,
      count(*) filter (where status in ('requested', 'approved') and due_at < now() + interval '1 day')::int as due,
      count(*) filter (where status = 'failed')::int as failed
    from plugin_account_deletion.requests`
  const [a] = await db`select count(*)::int as n from plugin_account_deletion.audit where completed_at > now() - interval '30 days'`
  return { open: c.open, due: c.due, failed: c.failed, completed: a.n }
}

async function draw(db: Sql, st: State, detail?: Record<string, unknown>): Promise<Block[]> {
  const f = FILTERS[st.tab] ?? FILTERS.open
  const statuses = f.statuses
  const [{ total }] = await db`select count(*)::int as total from plugin_account_deletion.requests
    where ${statuses === null} or status = any(${statuses ?? []})`
  const rows = await db`select id, status, user_id, reason, requested_at, due_at, error from plugin_account_deletion.requests
    where ${statuses === null} or status = any(${statuses ?? []})
    order by requested_at desc, id desc limit ${PAGE_SIZE} offset ${(st.page - 1) * PAGE_SIZE}`
  const c = await counts(db)
  const list = table([
    { key: 'id', label: 'Request', type: 'number' }, { key: 'status', label: 'Status', type: 'badge' },
    { key: 'user_id', label: 'User', type: 'code' }, { key: 'requested_at', label: 'Requested', type: 'date' },
    { key: 'due_at', label: 'Due', type: 'date' }, { key: 'error', label: 'Error' },
  ], rows.map((r) => ({ ...r, id: Number(r.id), status: { text: String(r.status), tone: TONE[String(r.status)] ?? 'default' } })), {
    id: 'requests',
    empty: `No ${f.label.toLowerCase()} requests.`,
    paging: { page: st.page, page_size: PAGE_SIZE, total, action: 'page' },
    row_actions: [
      { label: 'Details', action: 'detail' },
      { label: 'Approve', action: 'approve', tone: 'primary' },
      { label: 'Reject', action: 'reject', confirm: 'Reject this request? The user keeps the account.' },
      { label: 'Delete now', action: 'delete_now', tone: 'danger', confirm: 'Delete this user now? This cannot be undone: the app rows of the user go too.' },
    ],
  })
  const blocks: Block[] = [
    stats([
      { label: 'Open', value: c.open }, { label: 'Due in 24 h', value: c.due, tone: c.due ? 'warn' : 'default' },
      { label: 'Completed (30 days)', value: c.completed, tone: 'ok' }, { label: 'Failed', value: c.failed, tone: c.failed ? 'danger' : 'default' },
    ]),
    tabs('status', Object.entries(FILTERS).map(([id, x]) => ({ id, label: x.label, blocks: id === st.tab ? [list] : [] })),
      { active: f === FILTERS[st.tab] ? st.tab : 'open', action: 'tab' }),
  ]
  if (detail) blocks.push(modal('detail', `Request ${detail.id}`, [json(detail, { title: 'Request' })], { open: true }))
  return [page('Requests', blocks, {
    description: 'Approve, reject or delete at once. In manual mode a request waits for an approval; a failed one waits for an operator.',
  })]
}

function idOf(v: unknown): number | null {
  const n = Number(v)
  return Number.isSafeInteger(n) && n > 0 ? n : null
}

async function run(ctx: Context<State>): Promise<Answer> {
  const { action, values: v, db } = ctx
  const st: State = { tab: ctx.state?.tab ?? 'open', page: Math.max(1, ctx.state?.page ?? 1) }
  let extra: Extra = {}
  let detail: Record<string, unknown> | undefined
  const id = idOf(v.id)
  switch (action) {
    case 'tab':
      if (typeof v.tab === 'string' && v.tab in FILTERS) st.tab = v.tab
      st.page = 1
      break
    case 'page':
      st.page = Math.max(1, Number(v.page) || 1)
      break
    case 'detail': {
      const [r] = id ? await db`select * from plugin_account_deletion.requests where id = ${id}` : []
      if (r) detail = { ...r, id: Number(r.id) }
      else extra = { toast: toast('No such request.', 'warn') }
      break
    }
    case 'approve': {
      const [r] = id ? await db`update plugin_account_deletion.requests set status = 'approved', approved_at = now()
        where id = ${id} and status = 'requested' returning id` : []
      extra = { toast: r ? toast(`Approved request ${id}`) : toast(`Request ${v.id} is not waiting for an approval.`, 'warn') }
      break
    }
    case 'reject': {
      const [r] = id ? await db`update plugin_account_deletion.requests set status = 'cancelled', cancelled_at = now(),
        note = ${'rejected by ' + (ctx.user.name || 'an operator') + ' in the panel'}
        where id = ${id} and status in ('requested', 'approved', 'failed') returning id` : []
      extra = { toast: r ? toast(`Rejected request ${id}`) : toast(`Request ${v.id} is not open.`, 'warn') }
      break
    }
    case 'delete_now': {
      const [r] = id ? await db`select status from plugin_account_deletion.requests where id = ${id}` : []
      if (!r || !['requested', 'approved', 'failed'].includes(r.status)) {
        extra = { toast: toast(`Request ${v.id} is not open.`, 'warn') }
        break
      }
      const [{ s }] = await db`select plugin_account_deletion.complete_request(${id}) as s`
      extra = { toast: s === 'completed' ? toast(`Deleted the user of request ${id}`) : toast(`Request ${id}: ${s}`, 'danger') }
      break
    }
  }
  return answer(await draw(db, st, detail), { ...extra, state: st })
}

handler(run)
