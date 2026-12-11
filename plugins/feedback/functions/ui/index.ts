// The panel page "Feedback" (a ui function: only the panel calls it, never a client).
// Stats, tabs by status with a paged table, a detail dialog with the triage form (status, note), bulk status
// changes and a CSV download of the open tab.
import {
  answer, download, field, form, handler, json, modal, page, stats, table, tabs, toast,
  type Answer, type Block, type Context, type Sql, type Tone,
} from './ui.ts'

const PAGE_SIZE = 25
const CSV_MAX = 10000
const STATUSES = ['new', 'triaged', 'in_progress', 'done', 'wontfix']
const TABS: Record<string, { label: string; statuses: string[] }> = {
  open: { label: 'Open', statuses: ['new', 'triaged', 'in_progress'] },
  new: { label: 'New', statuses: ['new'] },
  triaged: { label: 'Triaged', statuses: ['triaged'] },
  in_progress: { label: 'In progress', statuses: ['in_progress'] },
  done: { label: 'Done', statuses: ['done'] },
  wontfix: { label: "Won't fix", statuses: ['wontfix'] },
  all: { label: 'All', statuses: STATUSES },
}
const TONE: Record<string, Tone> = { new: 'info', triaged: 'warn', in_progress: 'warn', done: 'ok', wontfix: 'default' }

interface State { tab: string; page: number }
type Extra = Omit<Answer, 'ui' | 'blocks'>

const idList = (v: unknown): number[] =>
  (Array.isArray(v) ? v : [v]).map(Number).filter((n) => Number.isSafeInteger(n) && n > 0).slice(0, 500)

// csvCell quotes a value; a leading =, +, - or @ gets a quote mark so a spreadsheet does not run it as a formula.
function csvCell(v: unknown): string {
  let s = v === null || v === undefined ? '' : v instanceof Date ? v.toISOString() : String(v)
  if (/^[=+\-@\t\r]/.test(s)) s = "'" + s
  return /[",\n\r]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s
}

async function draw(db: Sql, st: State, detail?: Record<string, unknown>, errors?: Record<string, string>): Promise<Block[]> {
  const t = TABS[st.tab] ?? TABS.open
  const [c] = await db`select count(*) filter (where status = 'new')::int as new,
      count(*) filter (where status in ('triaged', 'in_progress'))::int as working,
      count(*) filter (where created_at > now() - interval '7 days')::int as week,
      count(*) filter (where status = 'new' and category = 'bug')::int as bugs
    from plugin_feedback.items`
  const [{ total }] = await db`select count(*)::int as total from plugin_feedback.items where status = any(${t.statuses})`
  const rows = await db`select i.id, i.created_at, i.category, left(i.message, 140) as message, i.app_version, i.status,
      coalesce(u.email, i.user_id::text, '') as reporter
    from plugin_feedback.items i left join auth.users u on u.id = i.user_id
    where i.status = any(${t.statuses}) order by i.id desc limit ${PAGE_SIZE} offset ${(st.page - 1) * PAGE_SIZE}`
  const list = table([
    { key: 'id', label: 'Report', type: 'number' }, { key: 'created_at', label: 'Sent', type: 'date' },
    { key: 'category', label: 'Category', type: 'badge' }, { key: 'message', label: 'Message' },
    { key: 'reporter', label: 'Reporter' }, { key: 'app_version', label: 'App' }, { key: 'status', label: 'Status', type: 'badge' },
  ], rows.map((r) => ({ ...r, id: Number(r.id), status: { text: String(r.status), tone: TONE[String(r.status)] ?? 'default' } })), {
    id: 'items', empty: `No ${t.label.toLowerCase()} reports.`, selectable: true,
    paging: { page: st.page, page_size: PAGE_SIZE, total, action: 'page' },
    row_actions: [{ label: 'Open', action: 'detail' }],
    bulk_actions: [
      { label: 'Mark triaged', action: 'bulk_triaged' }, { label: 'Mark done', action: 'bulk_done' },
      { label: "Won't fix", action: 'bulk_wontfix', confirm: "Mark the selected reports as won't fix?" },
    ],
  })
  const blocks: Block[] = [
    stats([
      { label: 'New', value: c.new, tone: c.new ? 'info' : 'default' }, { label: 'New bugs', value: c.bugs, tone: c.bugs ? 'warn' : 'default' },
      { label: 'Being worked on', value: c.working }, { label: 'Last 7 days', value: c.week },
    ]),
    tabs('status', Object.entries(TABS).map(([id, x]) => ({ id, label: x.label, blocks: id === st.tab ? [list] : [] })),
      { active: TABS[st.tab] ? st.tab : 'open', action: 'tab' }),
  ]
  if (detail) {
    blocks.push(modal('detail', `Report ${detail.id}`, [
      json(detail, { title: 'Report' }),
      form('triage', 'triage', [
        field.select('status', 'Status', STATUSES, { required: true, default: detail.status }),
        field.textarea('note', 'Note', { rows: 3, max_length: 4000, default: detail.note, help: 'For the team; the reporter does not see it.' }),
      ], { submit: 'Save', values: { id: detail.id } }),
    ], { open: true }))
  }
  return [page('Feedback', blocks, {
    description: 'Reports from the app. A screenshot is a storage path: open it in Storage.',
    actions: [download('Download CSV', 'csv')],
  })]
}

async function detailOf(db: Sql, id: number): Promise<Record<string, unknown> | undefined> {
  const [r] = await db`select i.id, i.created_at, i.updated_at, i.status, i.category, i.message, i.note, i.app_version, i.device,
      i.user_id, u.email as user_email, i.contact, i.screenshot_path
    from plugin_feedback.items i left join auth.users u on u.id = i.user_id where i.id = ${id}`
  return r ? { ...r, id: Number(r.id) } : undefined
}

async function csv(db: Sql, st: State): Promise<Answer> {
  const t = TABS[st.tab] ?? TABS.open
  const rows = await db`select i.id, i.created_at, i.status, i.category, i.message, i.note, i.app_version, i.device,
      i.user_id, u.email as user_email, i.contact, i.screenshot_path
    from plugin_feedback.items i left join auth.users u on u.id = i.user_id
    where i.status = any(${t.statuses}) order by i.id desc limit ${CSV_MAX}`
  const cols = ['id', 'created_at', 'status', 'category', 'message', 'note', 'app_version', 'device', 'user_id', 'user_email', 'contact', 'screenshot_path']
  const lines = [cols.join(','), ...rows.map((r) => cols.map((k) => csvCell(r[k])).join(','))]
  let text = lines.join('\n') + '\n'
  // The panel takes a download of at most 1 MB.
  while (new TextEncoder().encode(text).length > 1_000_000) {
    lines.splice(Math.floor(lines.length * 0.9))
    text = lines.join('\n') + '\n'
  }
  return answer([], { download: { filename: `feedback-${st.tab}.csv`, mime: 'text/csv', text }, state: st })
}

handler<State>(async (ctx: Context<State>) => {
  const { action, values: v, db } = ctx
  const st: State = { tab: ctx.state?.tab ?? 'open', page: Math.max(1, ctx.state?.page ?? 1) }
  let extra: Extra = {}
  let detail: Record<string, unknown> | undefined
  switch (action) {
    case 'tab':
      if (typeof v.tab === 'string' && v.tab in TABS) st.tab = v.tab
      st.page = 1
      break
    case 'page':
      st.page = Math.max(1, Number(v.page) || 1)
      break
    case 'csv':
      return csv(db, st)
    case 'detail': {
      const [id] = idList(v.id)
      detail = id ? await detailOf(db, id) : undefined
      if (!detail) extra = { toast: toast('No such report.', 'warn') }
      break
    }
    case 'triage': {
      const [id] = idList(v.id)
      const status = String(v.status ?? '')
      const note = typeof v.note === 'string' ? v.note : ''
      const errors: Record<string, string> = {}
      if (!STATUSES.includes(status)) errors.status = `Pick one of ${STATUSES.join(', ')}.`
      if (note.length > 4000) errors.note = 'At most 4000 characters.'
      if (!id) return answer(await draw(db, st), { toast: toast('No such report.', 'warn'), state: st })
      if (Object.keys(errors).length) return answer(await draw(db, st, await detailOf(db, id)), { errors, state: st })
      const r = await db`update plugin_feedback.items set status = ${status}, note = ${note}, updated_at = now() where id = ${id}`
      extra = r.count ? { toast: toast(`Report ${id}: ${status}`), close: true } : { toast: toast('No such report.', 'warn') }
      break
    }
    case 'bulk_triaged':
    case 'bulk_done':
    case 'bulk_wontfix': {
      const status = action.slice(5)
      const r = await db`update plugin_feedback.items set status = ${status}, updated_at = now() where id = any(${idList(v.ids)})`
      extra = { toast: toast(`${r.count} report(s): ${status}`) }
      break
    }
  }
  return answer(await draw(db, st, detail), { ...extra, state: st })
})
