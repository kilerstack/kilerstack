// The panel page "Audit log" (a ui function: only the panel calls it, never a client).
// A search form, the entries with paging, a detail dialog (with the current row of an audited table when the
// plugin may read it), entries per day, the chain check and a CSV download of the search.
import {
  alert, answer, button, chart, download, field, form, handler, json, modal, page, table, toast,
  type Answer, type Block, type Context, type Sql, type Values,
} from './ui.ts'

const PAGE_SIZE = 25
const CSV_MAX = 10000
const VERIFY_MAX = 200000
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const DAY = /^\d{4}-\d{2}-\d{2}$/

interface Filter { action: string; actor: string; target: string; from: string; to: string }
interface State { page: number; f: Filter }
type Extra = Omit<Answer, 'ui' | 'blocks'>

const empty: Filter = { action: '', actor: '', target: '', from: '', to: '' }
const like = (s: string) => '%' + s.replace(/[\\%_]/g, (m) => '\\' + m) + '%'

// where builds the filter as one SQL fragment with parameters (no text from the user goes into the SQL).
function where(db: Sql, f: Filter) {
  const actorID = UUID.test(f.actor) ? f.actor : null
  return db`(${f.action} = '' or e.action ilike ${like(f.action)})
    and (${f.actor} = '' or e.actor_id = ${actorID}::uuid or e.actor ilike ${like(f.actor)} or u.email ilike ${like(f.actor)})
    and (${f.target} = '' or e.target ilike ${like(f.target)})
    and (${f.from} = '' or e.at >= ${f.from || null}::date)
    and (${f.to} = '' or e.at < ${f.to || null}::date + 1)`
}

function searchForm(f: Filter): Block {
  return form('search', 'search', [
    field.text('action', 'Action', { max_length: 100, default: f.action, placeholder: 'update' }),
    field.text('actor', 'Actor', { max_length: 200, default: f.actor, placeholder: 'user id, e-mail or role' }),
    field.text('target', 'Target', { max_length: 300, default: f.target, placeholder: 'public.orders:42' }),
    field.date('from', 'From', { default: f.from || undefined }),
    field.date('to', 'To', { default: f.to || undefined }),
  ], { submit: 'Search' })
}

async function draw(db: Sql, st: State, extra: Block[] = []): Promise<Block[]> {
  const w = where(db, st.f)
  const [{ total }] = await db`select count(*)::int as total from plugin_audit_log.entries e left join auth.users u on u.id = e.actor_id where ${w}`
  const rows = await db`select e.id, e.at, coalesce(u.email, e.actor_id::text, e.actor) as actor, e.action, e.target, e.source
    from plugin_audit_log.entries e left join auth.users u on u.id = e.actor_id
    where ${w} order by e.id desc limit ${PAGE_SIZE} offset ${(st.page - 1) * PAGE_SIZE}`
  const days = await db`select to_char(d, 'MM-DD') as day, count(e.id)::int as n
    from generate_series(date_trunc('day', now()) - interval '29 days', date_trunc('day', now()), interval '1 day') d
    left join plugin_audit_log.entries e on e.at >= d and e.at < d + interval '1 day'
    group by d order by d`
  return [page('Audit log', [
    ...extra,
    searchForm(st.f),
    table([
      { key: 'id', label: 'Entry', type: 'number' }, { key: 'at', label: 'Time', type: 'date' }, { key: 'actor', label: 'Actor' },
      { key: 'action', label: 'Action', type: 'code' }, { key: 'target', label: 'Target', type: 'code' }, { key: 'source', label: 'Source', type: 'badge' },
    ], rows.map((r) => ({ ...r, id: Number(r.id) })), {
      id: 'entries', empty: 'No entry matches.', paging: { page: st.page, page_size: PAGE_SIZE, total, action: 'page' },
      row_actions: [{ label: 'Details', action: 'detail' }],
    }),
    chart('bar', 'Entries per day (30 days)', [{ name: 'entries', points: days.map((r) => ({ x: r.day, y: r.n })) }], { x_label: 'day', y_label: 'entries' }),
  ], {
    description: 'Append-only, with a hash chain: Verify finds a changed, removed or inserted row.',
    actions: [button('Verify chain', 'verify'), download('Download CSV', 'csv')],
  })]
}

// currentRow reads the row an entry of a trigger names, when the plugin may read that table.
async function currentRow(db: Sql, target: string): Promise<unknown> {
  const m = /^([a-z_][a-z0-9_]*)\.([a-z_][a-z0-9_]*):(\d{1,18})$/.exec(target)
  if (!m) return undefined
  const [{ ok }] = await db`select coalesce(has_table_privilege(to_regclass(format('%I.%I', ${m[1]}::text, ${m[2]}::text)), 'select'), false) as ok`
  if (!ok) return 'the plugin may not read this table (add read:' + m[1] + '.' + m[2] + ')'
  const [r] = await db.unsafe(`select to_jsonb(t) as row from ${quote(m[1])}.${quote(m[2])} t where t.id::text = $1`, [m[3]])
  return r ? r.row : 'the row is gone'
}
const quote = (s: string) => '"' + s.replace(/"/g, '""') + '"'

function csvCell(v: unknown): string {
  let s = v === null || v === undefined ? '' : v instanceof Date ? v.toISOString() : typeof v === 'object' ? JSON.stringify(v) : String(v)
  if (/^[=+\-@\t\r]/.test(s)) s = "'" + s
  return /[",\n\r]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s
}

function filterOf(v: Values): { f: Filter; errors: Record<string, string> } {
  const s = (k: string, max: number) => String(v[k] ?? '').trim().slice(0, max)
  const f: Filter = { action: s('action', 100), actor: s('actor', 200), target: s('target', 300), from: s('from', 10), to: s('to', 10) }
  const errors: Record<string, string> = {}
  if (f.from && (!DAY.test(f.from) || isNaN(Date.parse(f.from)))) errors.from = 'Use a date (YYYY-MM-DD).'
  if (f.to && (!DAY.test(f.to) || isNaN(Date.parse(f.to)))) errors.to = 'Use a date (YYYY-MM-DD).'
  if (f.from && f.to && !errors.from && !errors.to && f.from > f.to) errors.to = 'To is before From.'
  return { f, errors }
}

handler<State>(async (ctx: Context<State>) => {
  const { action, values: v, db } = ctx
  const st: State = { page: Math.max(1, ctx.state?.page ?? 1), f: { ...empty, ...(ctx.state?.f ?? {}) } }
  let extra: Extra = {}
  const top: Block[] = []
  switch (action) {
    case 'search': {
      const { f, errors } = filterOf(v)
      if (Object.keys(errors).length) return answer(await draw(db, st), { errors, state: st })
      st.f = f
      st.page = 1
      break
    }
    case 'page':
      st.page = Math.max(1, Number(v.page) || 1)
      break
    case 'detail': {
      const id = Number(v.id)
      const [e] = Number.isSafeInteger(id) && id > 0 ? await db`select * from plugin_audit_log.entries where id = ${id}` : []
      if (!e) {
        extra = { toast: toast('No such entry.', 'warn') }
        break
      }
      const blocks: Block[] = [json({ ...e, id: Number(e.id) }, { title: 'Entry' })]
      const cur = await currentRow(db, String(e.target))
      if (cur !== undefined) blocks.push(json(cur, { title: 'Current row' }))
      top.push(modal('detail', `Entry ${id}`, blocks, { open: true }))
      break
    }
    case 'verify': {
      const [{ r }] = await db`select plugin_audit_log.verify(${VERIFY_MAX}) as r`
      if (r.ok) {
        top.push(alert(`Checked ${r.checked} entries${r.checked ? ` (#${r.first_id} to #${r.last_id})` : ''}. Head hash: ${r.head ?? '-'}. ` +
          'Keep the head hash somewhere else: a later check against it shows that nothing before it changed.', 'ok', { title: 'The chain is intact' }))
        extra = { toast: toast(`Chain OK: ${r.checked} entries`) }
      } else {
        top.push(alert(`Entry #${r.broken_id}: ${r.reason}. ${r.checked} entries before it are intact.`, 'danger', { title: 'The chain is broken' }))
        extra = { toast: toast(`Chain broken at #${r.broken_id}`, 'danger') }
      }
      break
    }
    case 'csv': {
      const rows = await db`select e.id, e.at, e.actor_id, u.email as actor_email, e.actor, e.action, e.target, e.source, e.details, e.hash
        from plugin_audit_log.entries e left join auth.users u on u.id = e.actor_id
        where ${where(db, st.f)} order by e.id desc limit ${CSV_MAX}`
      const cols = ['id', 'at', 'actor_id', 'actor_email', 'actor', 'action', 'target', 'source', 'details', 'hash']
      const lines = [cols.join(','), ...rows.map((r) => cols.map((k) => csvCell(r[k])).join(','))]
      let text = lines.join('\n') + '\n'
      while (new TextEncoder().encode(text).length > 1_000_000) {
        lines.splice(Math.floor(lines.length * 0.9))
        text = lines.join('\n') + '\n'
      }
      return answer([], { download: { filename: 'audit-log.csv', mime: 'text/csv', text }, state: st })
    }
  }
  return answer(await draw(db, st, top), { ...extra, state: st })
})
