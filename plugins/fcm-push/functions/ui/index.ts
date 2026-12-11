// The panel pages of fcm-push (a ui function: only the panel calls it, never a client).
//   send     a test notification to one user (the same code as the send function, push.ts), the result per
//            device, and a chart of sent and failed messages per day
//   devices  the registered devices: search, paging, delete (the token is never shown)
import {
  answer, card, chart, empty, field, form, handler, page, stats, table, toast,
  type Answer, type Block, type Context, type Sql,
} from './ui.ts'
import { HttpError, parseInput, send } from './push.ts'

const PAGE_SIZE = 20
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
type Extra = Omit<Answer, 'ui' | 'blocks'>

async function perDay(db: Sql): Promise<Block> {
  const rows = await db`select to_char(d, 'MM-DD') as day,
      count(l.id) filter (where l.status = 'sent')::int as sent, count(l.id) filter (where l.status <> 'sent')::int as failed
    from generate_series(date_trunc('day', now()) - interval '13 days', date_trunc('day', now()), interval '1 day') d
    left join plugin_fcm_push.log l on l.sent_at >= d and l.sent_at < d + interval '1 day'
    group by d order by d`
  return chart('line', 'Messages per day (14 days)', [
    { name: 'sent', points: rows.map((r) => ({ x: r.day, y: r.sent })) },
    { name: 'failed', points: rows.map((r) => ({ x: r.day, y: r.failed })) },
  ], { x_label: 'day', y_label: 'messages' })
}

type Values = Record<string, unknown>

// sendForm keeps what the user typed (sent) when a send fails without a field error.
function sendForm(sent: Values = {}): Block {
  return form('test', 'send', [
    field.user('user', 'User', { required: true, help: 'Every device of this user gets the notification.', default: sent.user }),
    field.text('title', 'Title', { required: true, max_length: 200, default: sent.title ?? 'Test notification' }),
    field.textarea('body', 'Body', { rows: 3, max_length: 2000, default: sent.body ?? 'Sent from the kilerstack panel.' }),
    field.json('data', 'Data (JSON object of strings)', { rows: 3, help: 'Optional, for example {"screen": "inbox"}.', default: sent.data ?? undefined }),
  ], { submit: 'Send test' })
}

type Result = { sent: number; failed: number; results: Record<string, unknown>[] }

async function sendPage(db: Sql, res?: Result, sent: Values = {}): Promise<Block[]> {
  const [c] = await db`select count(*)::int as devices,
      (select count(*)::int from plugin_fcm_push.log where status = 'sent' and sent_at > now() - interval '1 day') as sent,
      (select count(*)::int from plugin_fcm_push.log where status <> 'sent' and sent_at > now() - interval '1 day') as failed
    from plugin_fcm_push.devices`
  const out: Block[] = [
    stats([{ label: 'Devices', value: c.devices }, { label: 'Sent (24 h)', value: c.sent, tone: 'ok' },
      { label: 'Failed (24 h)', value: c.failed, tone: c.failed ? 'danger' : 'default' }]),
    sendForm(sent),
  ]
  if (res) {
    out.push(card(`Result: ${res.sent} sent, ${res.failed} failed`, {
      blocks: [res.results.length
        ? table([
          { key: 'device_id', label: 'Device', type: 'number' }, { key: 'platform', label: 'Platform' },
          { key: 'status', label: 'Status', type: 'badge' }, { key: 'error', label: 'Error' },
        ], res.results.map((r, i) => ({
          id: i + 1, device_id: r.device_id as number, platform: r.platform as string, error: (r.error as string) ?? '',
          status: { text: String(r.status), tone: r.status === 'sent' ? 'ok' : r.status === 'unregistered' ? 'warn' : 'danger' },
        })))
        : empty('No devices', { text: 'This user has no registered device.' })],
    }))
  }
  out.push(await perDay(db))
  return [page('Send test', out, { description: 'Sends through the same code as the send function. Tokens are never shown.' })]
}

// fieldOf maps a refusal of parseInput to the form field it is about.
function fieldOf(msg: string): string {
  if (msg.startsWith('title')) return 'title'
  if (msg.startsWith('body')) return 'body'
  if (msg.startsWith('data')) return 'data'
  if (msg.startsWith('user_ids')) return 'user'
  return 'title'
}

async function runSend(ctx: Context): Promise<Answer> {
  const { action, values: v, db } = ctx
  if (action !== 'send') return answer(await sendPage(db))
  const user = String(v.user ?? '').trim()
  if (!UUID.test(user)) return answer(await sendPage(db), { errors: { user: 'Pick a user (a user id).' } })
  const [known] = await db`select 1 from auth.users where id = ${user}::uuid`
  if (!known) return answer(await sendPage(db), { errors: { user: 'No user has this id.' } })
  try {
    const inp = parseInput({ user_ids: [user], title: v.title ?? '', body: v.body ?? '', data: v.data ?? null })
    const res = await send(db, inp) as Result
    return answer(await sendPage(db, res), { toast: toast(`Sent to ${res.sent} of ${res.results.length} device(s)`, res.failed ? 'warn' : 'ok') })
  } catch (e) {
    if (!(e instanceof HttpError)) throw e
    if (e.status === 400) return answer(await sendPage(db), { errors: { [fieldOf(e.message)]: e.message } })
    return answer(await sendPage(db, undefined, v), { toast: toast(`Not sent: ${e.message}`, 'danger') })
  }
}

interface DevState { page: number; q: string }

async function devicesPage(db: Sql, st: DevState): Promise<Block[]> {
  const q = st.q
  const like = '%' + q.replace(/[\\%_]/g, (m) => '\\' + m) + '%'
  const isID = UUID.test(q)
  const [{ total }] = await db`select count(*)::int as total from plugin_fcm_push.devices d left join auth.users u on u.id = d.user_id
    where ${q} = '' or (${isID} and d.user_id = ${isID ? q : null}::uuid) or u.email ilike ${like} or d.platform = ${q}`
  const rows = await db`select d.id, d.user_id, u.email, d.platform, d.app_version, d.locale, d.last_seen_at
    from plugin_fcm_push.devices d left join auth.users u on u.id = d.user_id
    where ${q} = '' or (${isID} and d.user_id = ${isID ? q : null}::uuid) or u.email ilike ${like} or d.platform = ${q}
    order by d.last_seen_at desc, d.id desc limit ${PAGE_SIZE} offset ${(st.page - 1) * PAGE_SIZE}`
  return [page('Devices', [
    form('search', 'search', [field.text('q', 'Search', { max_length: 200, default: q, placeholder: 'E-mail, user id or platform (ios, android, web)' })],
      { submit: 'Search' }),
    table([
      { key: 'id', label: 'Device', type: 'number' }, { key: 'email', label: 'User' }, { key: 'platform', label: 'Platform', type: 'badge' },
      { key: 'app_version', label: 'App version' }, { key: 'locale', label: 'Locale' }, { key: 'last_seen_at', label: 'Last seen', type: 'date' },
    ], rows.map((r) => ({ ...r, id: Number(r.id), email: r.email ?? r.user_id })), {
      id: 'devices', empty: q ? 'No device matches.' : 'No device is registered yet.',
      paging: { page: st.page, page_size: PAGE_SIZE, total, action: 'page' },
      row_actions: [{ label: 'Delete', action: 'delete', tone: 'danger', confirm: 'Delete this device? It gets no notification until the app registers again.' }],
    }),
  ], { description: 'The app registers devices with the register function. The panel never shows a token.' })]
}

async function runDevices(ctx: Context<DevState>): Promise<Answer> {
  const { action, values: v, db } = ctx
  const st: DevState = { page: Math.max(1, ctx.state?.page ?? 1), q: ctx.state?.q ?? '' }
  let extra: Extra = {}
  if (action === 'search') {
    st.q = String(v.q ?? '').trim().slice(0, 200)
    st.page = 1
  } else if (action === 'page') {
    st.page = Math.max(1, Number(v.page) || 1)
  } else if (action === 'delete') {
    const r = await db`delete from plugin_fcm_push.devices where id = ${Number(v.id) || 0}`
    extra = { toast: r.count ? toast(`Deleted device ${v.id}`) : toast('No such device.', 'warn') }
  }
  return answer(await devicesPage(db, st), { ...extra, state: st })
}

handler((ctx) => {
  if (ctx.page === 'send') return runSend(ctx)
  if (ctx.page === 'devices') return runDevices(ctx as Context<DevState>)
  return [page('Unknown page', [{ type: 'alert', level: 'danger', text: `This function has no page ${ctx.page}.` }])]
})
