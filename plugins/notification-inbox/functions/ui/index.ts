// The panel page "Inbox" of notification-inbox (a ui function: only the panel calls it, never a client).
// Stats, a send form (one user with the user picker, every user or an e-mail domain), a chart of messages per
// day and the log of sends with paging and a detail dialog.
import {
  answer, chart, field, form, handler, json, modal, page, stats, table, toast,
  type Answer, type Block, type Context, type Sql, type Values,
} from './ui.ts'
import type postgres from 'npm:postgres@3.4.5'

const PAGE_SIZE = 20
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const SEGMENTS = [
  { value: 'user', label: 'One user' }, { value: 'all', label: 'Every user' }, { value: 'email_domain', label: 'E-mail domain' },
]

interface State { page: number }
type Extra = Omit<Answer, 'ui' | 'blocks'>
type Tx = postgres.TransactionSql

// The row policy of items hides every row unless the call says it is an operator's.
const asAdmin = <T>(db: Sql, fn: (tx: Tx) => Promise<T>): Promise<T> =>
  db.begin(async (tx) => {
    await tx`select set_config('plugin_notification_inbox.admin', 'on', true)`
    return fn(tx)
  }) as unknown as Promise<T>

function sendForm(v: Values = {}): Block {
  return form('send', 'send', [
    field.select('segment', 'Send to', SEGMENTS, { required: true, default: v.segment ?? 'user' }),
    field.user('user', 'User', { help: 'For "One user".', default: v.user }),
    field.text('domain', 'E-mail domain', { max_length: 253, placeholder: 'example.com', help: 'For "E-mail domain".', default: v.domain }),
    field.text('title', 'Title', { required: true, max_length: 200, default: v.title }),
    field.textarea('body', 'Body', { rows: 3, max_length: 4000, default: v.body }),
    field.json('data', 'Data (JSON object)', { rows: 3, help: 'Optional, for example {"screen": "orders", "id": 42}.', default: v.data ?? undefined }),
  ], { submit: 'Send' })
}

async function draw(db: Sql, st: State, keep: Values = {}, detail?: Record<string, unknown>): Promise<Block[]> {
  const c = await asAdmin(db, async (tx) => {
    const [x] = await tx`select count(*)::int as items, count(*) filter (where read_at is null)::int as unread,
        count(distinct user_id) filter (where read_at is null)::int as users from plugin_notification_inbox.items`
    const days = await tx`select to_char(d, 'MM-DD') as day, count(i.id)::int as n
      from generate_series(date_trunc('day', now()) - interval '13 days', date_trunc('day', now()), interval '1 day') d
      left join plugin_notification_inbox.items i on i.created_at >= d and i.created_at < d + interval '1 day'
      group by d order by d`
    return { items: x.items as number, unread: x.unread as number, users: x.users as number, days }
  })
  const [{ total, today }] = await db`select count(*)::int as total,
      count(*) filter (where created_at > now() - interval '1 day')::int as today from plugin_notification_inbox.sends`
  const rows = await db`select id, created_at, source, actor, segment, title, recipients, push from plugin_notification_inbox.sends
    order by id desc limit ${PAGE_SIZE} offset ${(st.page - 1) * PAGE_SIZE}`
  const push = (Deno.env.get('PLUGIN_NOTIFICATION_INBOX_SETTING_ALSO_PUSH') ?? '') === 'true'
  const blocks: Block[] = [
    stats([
      { label: 'Messages', value: c.items }, { label: 'Unread', value: c.unread, tone: c.unread ? 'info' : 'default' },
      { label: 'Users with unread', value: c.users }, { label: 'Sends (24 h)', value: today },
      { label: 'Also push', value: push ? 'on' : 'off', help: 'Setting also_push: queue a push through fcm-push when it is installed.' },
    ]),
    sendForm(keep),
    chart('bar', 'Messages per day (14 days)', [{ name: 'messages', points: c.days.map((r: Record<string, unknown>) => ({ x: r.day as string, y: r.n as number })) }],
      { x_label: 'day', y_label: 'messages' }),
    table([
      { key: 'created_at', label: 'Sent', type: 'date' }, { key: 'segment', label: 'To', type: 'code' }, { key: 'title', label: 'Title' },
      { key: 'recipients', label: 'Recipients', type: 'number' }, { key: 'source', label: 'From', type: 'badge' }, { key: 'push', label: 'Push' },
    ], rows.map((r) => ({ ...r, id: Number(r.id), source: { text: String(r.source), tone: r.source === 'panel' ? 'info' : 'default' } })), {
      id: 'sends', title: 'Inbox log', empty: 'Nothing was sent yet.',
      paging: { page: st.page, page_size: PAGE_SIZE, total, action: 'page' },
      row_actions: [{ label: 'Details', action: 'detail' }],
    }),
  ]
  if (detail) blocks.push(modal('detail', `Send ${detail.id}`, [json(detail, { title: 'Send' })], { open: true }))
  return [page('Inbox', blocks, { description: 'Messages land in the in-app inbox of each user; the app reads them with the api function.' })]
}

async function send(ctx: Context<State>, st: State): Promise<Answer> {
  const { values: v, db } = ctx
  const errors: Record<string, string> = {}
  const seg = String(v.segment ?? '')
  const segment: Record<string, unknown> = { kind: seg }
  if (seg === 'user') {
    const user = String(v.user ?? '').trim()
    if (!UUID.test(user)) errors.user = 'Pick a user.'
    segment.user_id = user
  } else if (seg === 'email_domain') {
    const d = String(v.domain ?? '').trim().toLowerCase()
    if (!/^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$/.test(d)) errors.domain = 'Write a domain such as example.com.'
    segment.domain = d
  } else if (seg !== 'all') {
    errors.segment = 'Pick who gets the message.'
  }
  const title = String(v.title ?? '').trim()
  if (!title || title.length > 200) errors.title = 'Write a title of at most 200 characters.'
  const data = v.data ?? null
  if (data !== null && (typeof data !== 'object' || Array.isArray(data))) errors.data = 'Data must be a JSON object.'
  if (Object.keys(errors).length) return answer(await draw(db, st, v), { errors, state: st })
  try {
    const [{ r }] = await db`select plugin_notification_inbox.send_to(${db.json(segment as never)}, ${title}, ${String(v.body ?? '')},
      ${data === null ? null : db.json(data as never)}, 'panel', ${ctx.user.name || 'panel'}) as r`
    st.page = 1
    const push = r.push ? ` Push: ${r.push}.` : ''
    return answer(await draw(db, st), { state: st, toast: toast(`Sent to ${r.recipients} user(s).${push}`, r.recipients ? 'ok' : 'warn') })
  } catch (e) {
    const err = e as { code?: string; message?: string }
    if (err.code !== '22023') throw e
    const msg = String(err.message)
    const key = msg.startsWith('no user') || msg.startsWith('user') ? 'user' : msg.startsWith('domain') ? 'domain'
      : msg.startsWith('body') ? 'body' : msg.startsWith('data') ? 'data' : msg.startsWith('the segment') ? 'segment' : 'title'
    return answer(await draw(db, st, v), { errors: { [key]: msg }, state: st })
  }
}

handler<State>(async (ctx) => {
  const { action, values: v, db } = ctx
  const st: State = { page: Math.max(1, ctx.state?.page ?? 1) }
  let extra: Extra = {}
  let detail: Record<string, unknown> | undefined
  switch (action) {
    case 'send':
      return send(ctx, st)
    case 'page':
      st.page = Math.max(1, Number(v.page) || 1)
      break
    case 'detail': {
      const id = Number(v.id)
      const [s] = Number.isSafeInteger(id) && id > 0 ? await db`select * from plugin_notification_inbox.sends where id = ${id}` : []
      if (!s) {
        extra = { toast: toast('No such send.', 'warn') }
        break
      }
      const [r] = await asAdmin(db, async (tx) => await tx`select count(*)::int as delivered, count(read_at)::int as read
        from plugin_notification_inbox.items where send_id = ${id}`)
      detail = { ...s, id: Number(s.id), still_in_inboxes: r.delivered, read: r.read }
      break
    }
  }
  return answer(await draw(db, st, {}, detail), { ...extra, state: st })
})
