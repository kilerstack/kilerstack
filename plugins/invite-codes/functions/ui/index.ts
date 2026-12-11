// The panel page "Invite codes" (a ui function: only the panel calls it, never a client).
// Stats, a form that makes a batch, the codes (filter by batch, paging, disable and enable, bulk disable), a detail
// dialog with the redemptions, a chart of redemptions per day and a CSV download.
import {
  answer, card, chart, code, download, field, form, handler, json, modal, page, stats, table, toast,
  type Answer, type Block, type Context, type Sql, type Values,
} from './ui.ts'

const PAGE_SIZE = 25
const CSV_MAX = 10000
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

interface State { page: number; batch: string }
type Extra = Omit<Answer, 'ui' | 'blocks'>

const codeList = (v: unknown): string[] =>
  (Array.isArray(v) ? v : [v]).map((x) => String(x ?? '').trim().toUpperCase()).filter((x) => /^[A-Z0-9-]{4,40}$/.test(x)).slice(0, 1000)

function createForm(v: Values = {}): Block {
  return form('create', 'create', [
    field.number('count', 'How many', { required: true, min: 1, max: 1000, step: 1, default: v.count ?? 10 }),
    field.text('prefix', 'Prefix', { max_length: 10, default: v.prefix, placeholder: 'BETA', help: 'Optional: upper case letters and digits.' }),
    field.number('length', 'Random characters', { min: 6, max: 20, step: 1, default: v.length ?? 8 }),
    field.number('max_uses', 'Uses per code', { min: 1, max: 1000000, step: 1, default: v.max_uses ?? 1 }),
    field.datetime('expires_at', 'Expires', { default: v.expires_at, help: 'Optional.' }),
    field.text('batch', 'Batch name', { max_length: 60, default: v.batch, placeholder: 'launch-week' }),
    field.user('created_by', 'Referrer', { default: v.created_by, help: 'Optional: the user who shares these codes (a referral). That user cannot redeem them.' }),
    field.json('metadata', 'Metadata (JSON object)', { rows: 2, default: v.metadata ?? undefined, help: 'Given to the app on a redeem, for example {"plan": "pro", "days": 30}.' }),
  ], { submit: 'Create codes' })
}

async function draw(db: Sql, st: State, keep: Values = {}, top: Block[] = []): Promise<Block[]> {
  const [c] = await db`select count(*)::int as codes,
      count(*) filter (where not disabled and uses < max_uses and (expires_at is null or expires_at > now()))::int as active,
      (select count(*)::int from plugin_invite_codes.redemptions) as redeemed,
      (select count(*)::int from plugin_invite_codes.redemptions where redeemed_at > now() - interval '7 days') as week
    from plugin_invite_codes.codes`
  const b = st.batch
  const [{ total }] = await db`select count(*)::int as total from plugin_invite_codes.codes where ${b} = '' or batch = ${b}`
  const rows = await db`select code, batch, uses, max_uses, expires_at, disabled, created_at from plugin_invite_codes.codes
    where ${b} = '' or batch = ${b} order by created_at desc, code limit ${PAGE_SIZE} offset ${(st.page - 1) * PAGE_SIZE}`
  const days = await db`select to_char(d, 'MM-DD') as day, count(r.id)::int as n
    from generate_series(date_trunc('day', now()) - interval '29 days', date_trunc('day', now()), interval '1 day') d
    left join plugin_invite_codes.redemptions r on r.redeemed_at >= d and r.redeemed_at < d + interval '1 day'
    group by d order by d`
  const batches = await db`select batch from plugin_invite_codes.codes where batch <> '' group by batch order by max(created_at) desc limit 50`
  const state = (r: Record<string, unknown>) => r.disabled ? { text: 'disabled', tone: 'default' as const }
    : r.expires_at && new Date(r.expires_at as string) <= new Date() ? { text: 'expired', tone: 'warn' as const }
    : (r.uses as number) >= (r.max_uses as number) ? { text: 'used up', tone: 'info' as const } : { text: 'active', tone: 'ok' as const }
  return [page('Invite codes', [
    ...top,
    stats([
      { label: 'Codes', value: c.codes }, { label: 'Active', value: c.active, tone: 'ok' },
      { label: 'Redeemed', value: c.redeemed }, { label: 'Redeemed (7 days)', value: c.week },
    ]),
    createForm(keep),
    form('filter', 'filter', [
      field.select('batch', 'Batch', [{ value: '', label: 'All batches' }, ...batches.map((x) => String(x.batch))], { default: st.batch }),
    ], { submit: 'Show' }),
    table([
      { key: 'code', label: 'Code', type: 'code' }, { key: 'batch', label: 'Batch' }, { key: 'uses', label: 'Uses' },
      { key: 'expires_at', label: 'Expires', type: 'date' }, { key: 'state', label: 'State', type: 'badge' }, { key: 'created_at', label: 'Created', type: 'date' },
    ], rows.map((r) => ({ id: r.code, code: r.code, batch: r.batch, uses: `${r.uses}/${r.max_uses}`, expires_at: r.expires_at, state: state(r), created_at: r.created_at })), {
      id: 'codes', empty: 'No codes yet.', selectable: true,
      paging: { page: st.page, page_size: PAGE_SIZE, total, action: 'page' },
      row_actions: [
        { label: 'Details', action: 'detail' }, { label: 'Disable', action: 'disable', tone: 'danger' }, { label: 'Enable', action: 'enable' },
      ],
      bulk_actions: [{ label: 'Disable selected', action: 'disable_many', tone: 'danger', confirm: 'Disable the selected codes? They cannot be redeemed until you enable them.' }],
    }),
    chart('bar', 'Redemptions per day (30 days)', [{ name: 'redemptions', points: days.map((r) => ({ x: r.day, y: r.n })) }], { x_label: 'day', y_label: 'redemptions' }),
  ], { description: 'Codes are case-insensitive for the app. Each code counts its uses atomically.', actions: [download('Export CSV', 'csv')] })]
}

async function create(db: Sql, v: Values): Promise<{ errors?: Record<string, string>; codes?: string[] }> {
  const errors: Record<string, string> = {}
  const n = (k: string, min: number, max: number, def: number) => {
    const x = v[k] === null || v[k] === undefined || v[k] === '' ? def : Number(v[k])
    if (!Number.isInteger(x) || x < min || x > max) errors[k] = `Use a whole number from ${min} to ${max}.`
    return x
  }
  const count = n('count', 1, 1000, 10), len = n('length', 6, 20, 8), uses = n('max_uses', 1, 1000000, 1)
  const prefix = String(v.prefix ?? '').trim().toUpperCase()
  if (!/^([A-Z0-9]{1,10})?$/.test(prefix)) errors.prefix = 'Use 1-10 letters and digits.'
  const exp = String(v.expires_at ?? '').trim()
  if (exp && (isNaN(Date.parse(exp)) || Date.parse(exp) <= Date.now())) errors.expires_at = 'Pick a time in the future.'
  const by = String(v.created_by ?? '').trim()
  if (by && !UUID.test(by)) errors.created_by = 'Pick a user.'
  const meta = v.metadata ?? null
  if (meta !== null && (typeof meta !== 'object' || Array.isArray(meta))) errors.metadata = 'Use a JSON object.'
  const batch = String(v.batch ?? '').trim()
  if (batch.length > 60) errors.batch = 'At most 60 characters.'
  if (Object.keys(errors).length) return { errors }
  if (by) {
    const [u] = await db`select 1 from auth.users where id = ${by}::uuid`
    if (!u) return { errors: { created_by: 'No user has this id.' } }
  }
  const rows = await db`select plugin_invite_codes.create_batch(${count}, ${prefix}, ${len}, ${uses}, ${exp ? new Date(exp).toISOString() : null}::timestamptz,
    ${meta === null ? null : db.json(meta as never)}, ${batch}, ${by || null}::uuid) as code`
  return { codes: rows.map((r) => String(r.code)) }
}

function csvCell(v: unknown): string {
  let s = v === null || v === undefined ? '' : v instanceof Date ? v.toISOString() : typeof v === 'object' ? JSON.stringify(v) : String(v)
  if (/^[=+\-@\t\r]/.test(s)) s = "'" + s
  return /[",\n\r]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s
}

handler<State>(async (ctx: Context<State>) => {
  const { action, values: v, db } = ctx
  const st: State = { page: Math.max(1, ctx.state?.page ?? 1), batch: ctx.state?.batch ?? '' }
  let extra: Extra = {}
  const top: Block[] = []
  switch (action) {
    case 'create': {
      const r = await create(db, v)
      if (r.errors) return answer(await draw(db, st, v), { errors: r.errors, state: st })
      const codes = r.codes!
      top.push(card(`Created ${codes.length} code(s)`, { blocks: [code(codes.join('\n'), { language: 'text' })] }))
      extra = { toast: toast(`Created ${codes.length} code(s)`) }
      st.page = 1
      break
    }
    case 'filter':
      st.batch = String(v.batch ?? '').slice(0, 60)
      st.page = 1
      break
    case 'page':
      st.page = Math.max(1, Number(v.page) || 1)
      break
    case 'detail': {
      const [cd] = codeList(v.id)
      const [c] = cd ? await db`select * from plugin_invite_codes.codes where code = ${cd}` : []
      if (!c) {
        extra = { toast: toast('No such code.', 'warn') }
        break
      }
      const red = await db`select r.redeemed_at, r.user_id, u.email from plugin_invite_codes.redemptions r
        left join auth.users u on u.id = r.user_id where r.code = ${cd} order by r.redeemed_at desc limit 200`
      top.push(modal('detail', `Code ${cd}`, [
        json(c, { title: 'Code' }),
        table([{ key: 'redeemed_at', label: 'Redeemed', type: 'date' }, { key: 'email', label: 'User' }],
          red.map((r, i) => ({ id: i + 1, redeemed_at: r.redeemed_at, email: r.email ?? r.user_id })), { empty: 'Nobody redeemed it yet.' }),
      ], { open: true }))
      break
    }
    case 'disable':
    case 'enable':
    case 'disable_many': {
      const list = codeList(action === 'disable_many' ? v.ids : v.id)
      const r = await db`update plugin_invite_codes.codes set disabled = ${action !== 'enable'} where code = any(${list})`
      extra = { toast: toast(`${action === 'enable' ? 'Enabled' : 'Disabled'} ${r.count} code(s)`) }
      break
    }
    case 'csv': {
      const rows = await db`select c.code, c.batch, c.uses, c.max_uses, c.expires_at, c.disabled, c.created_by, c.metadata, c.created_at
        from plugin_invite_codes.codes c where ${st.batch} = '' or c.batch = ${st.batch} order by c.created_at desc, c.code limit ${CSV_MAX}`
      const cols = ['code', 'batch', 'uses', 'max_uses', 'expires_at', 'disabled', 'created_by', 'metadata', 'created_at']
      const text = [cols.join(','), ...rows.map((r) => cols.map((k) => csvCell(r[k])).join(','))].join('\n') + '\n'
      return answer([], { download: { filename: `invite-codes${st.batch ? '-' + st.batch.replace(/[^A-Za-z0-9._-]/g, '_') : ''}.csv`, mime: 'text/csv', text }, state: st })
    }
  }
  return answer(await draw(db, st, {}, top), { ...extra, state: st })
})
