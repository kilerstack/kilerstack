// The ui function of the e2e fixture ui-demo: every component of the catalog on the page "main", and
// actions that break the protocol on purpose (garbage, unknown component, 300 KB, 12 s, an exception).
import {
  alert, answer, badge, button, card, chart, code, confirm, divider, download, empty, field, form, grid, json, link, log,
  markdown, modal, opener, page, pageLink, respond, row, section, stack, stat, stats, table, tabs, toast,
  type Answer, type Block, type Context,
} from './ui.ts'

const H = '<script>alert(1)</script>"><img src=x onerror=alert(1)>'
const PAGE_SIZE = 2

interface State { tab?: string; page?: number; last?: Record<string, unknown> }

function itemForm(): Block {
  return form('new', 'save', [
    field.text('title', 'Title', { required: true, max_length: 40, help: 'At most 20 characters (the function checks).' }),
    field.textarea('note', 'Note', { rows: 3 }),
    field.number('n', 'Number', { min: 0, max: 100, step: 1, default: 7 }),
    field.select('kind', 'Kind', ['a', { value: 'b', label: 'Bee' }], { default: 'b' }),
    field.select('tags', 'Tags', ['x', 'y', 'z'], { multiple: true, default: ['x'] }),
    field.toggle('on_air', 'On air', { default: true }),
    field.date('day', 'Day'),
    field.datetime('at', 'At'),
    field.user('owner', 'Owner'),
    field.secret('token', 'Token'),
    field.json('meta', 'Meta', { default: { a: 1 } }),
  ], { submit: 'Save item', cancel: 'Cancel' })
}

async function draw(ctx: Context<State>, st: State, open = false): Promise<Block[]> {
  const db = ctx.db
  const pageNo = Math.max(1, Number(st.page ?? 1))
  const [{ count }] = await db`select count(*)::int as count from plugin_ui_demo.items`
  const rows = await db`select id, title, n, on_air, created_at from plugin_ui_demo.items order by id
    limit ${PAGE_SIZE} offset ${(pageNo - 1) * PAGE_SIZE}`
  const tab = st.tab ?? 'a'
  return [
    page('Everything', [
      stats([{ label: 'Items', value: count }, { label: 'Page', value: pageNo, tone: 'info' }, { label: H, value: H, help: H }]),
      grid(2, [stat('Users', 3, { tone: 'ok' }), card(H, { text: H, blocks: [badge(H, 'warn')], actions: [button('Card action', 'noop')] })]),
      tabs('tabs', [
        { id: 'a', label: 'Tab A', blocks: [markdown(`Tab **A** is active. ${H} [bad](javascript:alert(1)) [docs](https://docs.example.com/x)`)] },
        { id: 'b', label: 'Tab B', blocks: [alert('Tab B is active.', 'ok')] },
      ], { active: tab, action: 'tab' }),
      tabs('local', [{ id: 'one', label: 'Local one', blocks: [divider()] }, { id: 'two', label: 'Local two', blocks: [] }]),
      section('Items', [
        row([opener('New item', 'add'), button('Open with answer', 'open'), button('Wipe', 'wipe', { tone: 'danger', confirm: 'Delete every item?' }), opener('Ask first', 'sure'), download('Export CSV', 'export')]),
        table([
          { key: 'id', type: 'number' }, { key: 'title', label: 'Title' },
          { key: 'n', type: 'number', editable: true, min: 0, max: 100 }, { key: 'on_air', type: 'boolean', editable: true },
          { key: 'created_at', type: 'date' }, { key: 'state', type: 'badge' },
        ], rows.map((r) => ({ ...r, state: r.on_air ? { text: 'live', tone: 'ok' } : { text: 'off' } })), {
          id: 'items', paging: { page: pageNo, page_size: PAGE_SIZE, total: count, action: 'page' },
          row_actions: [{ label: 'Delete', action: 'del', tone: 'danger', confirm: 'Delete this item?' }],
          edit_action: 'edit', selectable: true, bulk_actions: [{ label: 'Delete selected', action: 'del_many', tone: 'danger' }],
        }),
      ], { collapsible: true }),
      stack([
        chart('line', 'Events per day', [{ name: 'sent', points: [{ x: 'd1', y: 1 }, { x: 'd2', y: 4 }, { x: 'd3', y: 2 }] },
          { name: 'failed', points: [{ x: 'd1', y: 0 }, { x: 'd2', y: 1 }, { x: 'd3', y: 0 }] }], { x_label: 'day', y_label: 'events' }),
        chart('bar', 'Per kind', [{ name: H, points: [{ x: H, y: 3 }, { x: 'b', y: 5 }] }]),
      ], { direction: 'row' }),
      log([{ time: '2026-01-01T00:00:00Z', text: 'older line' }, { time: '2026-01-02T00:00:00Z', text: 'newer line', level: 'warn' }], { title: 'Log' }),
      code('select 1;', { language: 'sql' }),
      json(st.last ?? { nothing: 'saved yet' }, { title: 'Last values' }),
      empty('Nothing here', { text: 'An empty state.', action: button('Fill', 'noop') }),
      link('Docs', 'https://docs.example.com/guide'), link('Plugins', '/projects'), pageLink('Other page', 'other'),
      link('Bad', 'javascript:alert(1)'),
      button('Go to other', 'go'), button('Close dialogs', 'close'), button('Echo user', 'echo'),
      modal('add', 'New item', [itemForm()], { open }),
      confirm('sure', 'Really?', 'noop', { text: H, confirm_label: 'Yes', tone: 'danger' }),
    ], { description: H, actions: [button('Reload', 'noop'), link('Docs', 'https://docs.example.com/')] }),
  ]
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))

async function run(ctx: Context<State>): Promise<Answer | Block[]> {
  if (ctx.page === 'other') return [page('Other page', [markdown('The other page.'), pageLink('Back', 'main')])]
  const st: State = { ...(ctx.state ?? {}) }
  const v = ctx.values
  const db = ctx.db
  let extra: Omit<Answer, 'ui' | 'blocks'> = {}
  let open = false
  switch (ctx.action) {
    case null:
    case 'noop':
      break
    case 'save': {
      const title = String(v.title ?? '').trim()
      const errors: Record<string, string> = {}
      if (!title) errors.title = 'Title is required.'
      else if (title.length > 20) errors.title = `At most 20 characters. ${H}`
      if (typeof v.n !== 'number') errors.n = 'Number must be a number.'
      if (Object.keys(errors).length) return answer(await draw(ctx, st, true), { errors, state: st })
      await db`insert into plugin_ui_demo.items (title, n, on_air) values (${title}, ${v.n as number}, ${v.on_air === true})`
      const { token: _secret, ...rest } = v
      st.last = { ...rest, token_set: typeof _secret === 'string' && _secret !== '' }
      extra = { toast: toast(`Saved ${title}`), close: true }
      break
    }
    case 'del':
      await db`delete from plugin_ui_demo.items where id = ${Number(v.id)}`
      extra = { toast: toast(`Deleted ${v.id}`) }
      break
    case 'del_many': {
      const ids = (Array.isArray(v.ids) ? v.ids : []).map(Number)
      await db`delete from plugin_ui_demo.items where id = any(${ids})`
      extra = { toast: toast(`Deleted ${ids.length}`) }
      break
    }
    case 'wipe':
      await db`delete from plugin_ui_demo.items`
      extra = { toast: toast('Wiped', 'warn') }
      break
    case 'edit': {
      if (v.column === 'n') await db`update plugin_ui_demo.items set n = ${Number(v.value)} where id = ${Number(v.id)}`
      else if (v.column === 'on_air') await db`update plugin_ui_demo.items set on_air = ${v.value === true} where id = ${Number(v.id)}`
      else return answer(await draw(ctx, st), { toast: toast(`Column ${String(v.column)} cannot change`, 'danger'), state: st })
      extra = { toast: toast(`Changed ${String(v.column)} of ${v.id} to ${JSON.stringify(v.value)}`) }
      break
    }
    case 'page':
      st.page = Number(v.page)
      break
    case 'tab':
      st.tab = String(v.tab)
      break
    case 'open':
      open = true
      break
    case 'close':
      extra = { close: true }
      break
    case 'go':
      return { ui: 1, redirect: 'other', toast: toast('Moved') }
    case 'echo':
      extra = { toast: toast(`You are ${ctx.user.name} (${ctx.user.kind}), target ${ctx.target}`) }
      break
    case 'export': {
      const rows = await db`select id, title from plugin_ui_demo.items order by id`
      return { ui: 1, download: { filename: 'items.csv', mime: 'text/csv', text: 'id,title\n' + rows.map((r) => `${r.id},${r.title}`).join('\n') + '\n' } }
    }
    case 'unknown':
      return { ui: 1, blocks: [{ type: 'marquee', text: 'x' } as unknown as Block, alert('Still here.', 'ok')] }
    case 'big':
      return answer(Array.from({ length: 20 }, () => markdown('x'.repeat(15000))))
    case 'slow':
      await sleep(12000)
      break
    case 'throw':
      throw new Error(`boom ${H}`)
    default:
      return answer(await draw(ctx, st), { toast: toast(`Unknown action ${ctx.action}`, 'danger'), state: st })
  }
  return answer(await draw(ctx, st, open), { refresh: 30, state: st, ...extra })
}

const ui = respond<State>(run)

Deno.serve(async (req) => {
  // A broken answer on purpose: not JSON at all.
  const body = await req.clone().json().catch(() => ({}))
  if (body?.action === 'garbage') return new Response('<html>not json</html>', { headers: { 'content-type': 'text/html' } })
  return ui(req)
})
