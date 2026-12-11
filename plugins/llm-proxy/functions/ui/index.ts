// The panel page "LLM usage" (a ui function: only the panel calls it, never a client).
// Stats of today, a chart of requests and tokens per day, the users of the last 7 days with their quota (edit and
// reset in a dialog), a form that sets a user's quota, the newest calls, and a test prompt through the same provider
// code as the chat function (provider.ts). The key is never shown.
import {
  alert, answer, card, chart, code, field, form, handler, modal, page, section, stats, table, toast,
  type Answer, type Block, type Context, type Sql, type Values,
} from './ui.ts'
import { call } from './provider.ts'

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const setting = (key: string) => (Deno.env.get(`PLUGIN_LLM_PROXY_SETTING_${key.toUpperCase()}`) ?? '').trim()
const allowed = () => (setting('allowed_models') || 'claude-opus-5-5,claude-sonnet-5-5,claude-haiku-5-5').split(',').map((s) => s.trim()).filter(Boolean)

type Extra = Omit<Answer, 'ui' | 'blocks'>

function quotaForm(v: Values = {}, id = 'quota'): Block {
  return form(id, 'set_quota', [
    field.user('user', 'User', { required: true, default: v.user }),
    field.number('requests_per_day', 'Requests per day', { required: true, min: 0, max: 1000000, step: 1, default: v.requests_per_day }),
    field.number('tokens_per_day', 'Tokens per day', { required: true, min: 0, max: 1000000000, step: 1, default: v.tokens_per_day }),
    field.text('note', 'Note', { max_length: 200, default: v.note }),
  ], { submit: 'Save quota' })
}

function testForm(v: Values = {}): Block {
  return form('test', 'test', [
    field.select('model', 'Model', allowed(), { required: true, default: v.model ?? (setting('default_model') || allowed()[0]) }),
    field.textarea('prompt', 'Prompt', { required: true, rows: 3, max_length: 4000, default: v.prompt ?? 'Say hello in five words.' }),
    field.number('max_tokens', 'Max tokens', { min: 1, max: 1024, step: 1, default: v.max_tokens ?? 256, help: 'The panel waits at most 8 seconds.' }),
  ], { submit: 'Send test prompt' })
}

async function draw(db: Sql, top: Block[] = [], keep: { quota?: Values; test?: Values } = {}): Promise<Block[]> {
  const [t] = await db`select count(*) filter (where status <> 'quota')::int as requests, coalesce(sum(input_tokens + output_tokens), 0)::int as tokens,
      count(*) filter (where status = 'error')::int as errors, count(*) filter (where status = 'quota')::int as refused_quota,
      count(distinct user_id)::int as users
    from plugin_llm_proxy.usage where at >= date_trunc('day', now() at time zone 'UTC') at time zone 'UTC'`
  const days = await db`select to_char(d, 'MM-DD') as day, count(u.id) filter (where u.status <> 'quota')::int as requests,
      coalesce(sum(u.input_tokens + u.output_tokens), 0)::int as tokens
    from generate_series(date_trunc('day', now()) - interval '13 days', date_trunc('day', now()), interval '1 day') d
    left join plugin_llm_proxy.usage u on u.at >= d and u.at < d + interval '1 day'
    group by d order by d`
  const users = await db`select x.user_id, u.email, x.requests7, x.tokens7, coalesce(dd.requests, 0) as today_requests, coalesce(dd.tokens, 0) as today_tokens,
      l.requests_per_day, l.tokens_per_day, (q.user_id is not null) as own
    from (select user_id, sum(requests)::int as requests7, sum(tokens)::int as tokens7 from plugin_llm_proxy.daily
          where day > (now() at time zone 'UTC')::date - 7 group by user_id
          union select user_id, 0, 0 from plugin_llm_proxy.quotas where user_id not in
          (select user_id from plugin_llm_proxy.daily where day > (now() at time zone 'UTC')::date - 7)) x
    left join auth.users u on u.id = x.user_id
    left join plugin_llm_proxy.daily dd on dd.user_id = x.user_id and dd.day = (now() at time zone 'UTC')::date
    cross join lateral plugin_llm_proxy.limits_of(x.user_id) l
    left join plugin_llm_proxy.quotas q on q.user_id = x.user_id
    order by x.tokens7 desc, u.email limit 200`
  const recent = await db`select g.id, g.at, coalesce(u.email, g.user_id::text, 'panel test') as who, g.model, g.input_tokens, g.output_tokens,
      g.status, g.latency_ms, g.error
    from plugin_llm_proxy.usage g left join auth.users u on u.id = g.user_id order by g.id desc limit 20`
  const blocks: Block[] = [...top]
  if (!Deno.env.get('PLUGIN_LLM_PROXY_API_KEY')) blocks.push(alert('Set the secret API_KEY: until then every call answers 503.', 'warn', { title: 'No API key' }))
  blocks.push(
    stats([
      { label: 'Requests today', value: t.requests }, { label: 'Tokens today', value: t.tokens },
      { label: 'Users today', value: t.users }, { label: 'Errors today', value: t.errors, tone: t.errors ? 'danger' : 'default' },
      { label: 'Over quota today', value: t.refused_quota, tone: t.refused_quota ? 'warn' : 'default' },
    ]),
    chart('line', 'Requests and tokens per day (14 days, UTC)', [
      { name: 'requests', points: days.map((r) => ({ x: r.day, y: r.requests })) },
      { name: 'tokens (thousands)', points: days.map((r) => ({ x: r.day, y: Math.round(r.tokens / 100) / 10 })) },
    ], { x_label: 'day' }),
    table([
      { key: 'email', label: 'User' }, { key: 'today', label: 'Today (requests / tokens)' }, { key: 'week', label: '7 days (requests / tokens)' },
      { key: 'quota', label: 'Quota per day' }, { key: 'own', label: 'Own quota', type: 'boolean' },
    ], users.map((r) => ({
      id: r.user_id, email: r.email ?? r.user_id, today: `${r.today_requests} / ${r.today_tokens}`, week: `${r.requests7} / ${r.tokens7}`,
      quota: `${r.requests_per_day} / ${r.tokens_per_day}`, own: r.own,
    })), {
      id: 'users', title: 'Users (7 days)', empty: 'No calls in the last 7 days.',
      row_actions: [
        { label: 'Edit quota', action: 'edit' },
        { label: 'Use defaults', action: 'reset', confirm: 'Remove this user\'s own quota? The default limits apply again.' },
      ],
    }),
    section('Quota of a user', [quotaForm(keep.quota)], {
      description: `Defaults for everyone else: ${setting('requests_per_day') || 50} requests and ${setting('tokens_per_day') || 50000} tokens per day (settings). 0 blocks the user.`,
      collapsible: true, collapsed: !keep.quota,
    }),
    table([
      { key: 'at', label: 'Time', type: 'date' }, { key: 'who', label: 'User' }, { key: 'model', label: 'Model', type: 'code' },
      { key: 'input_tokens', label: 'In', type: 'number' }, { key: 'output_tokens', label: 'Out', type: 'number' },
      { key: 'status', label: 'Status', type: 'badge' }, { key: 'latency_ms', label: 'ms', type: 'number' }, { key: 'error', label: 'Error' },
    ], recent.map((r) => ({ ...r, id: Number(r.id), status: { text: String(r.status), tone: r.status === 'ok' ? 'ok' : r.status === 'quota' ? 'warn' : 'danger' } })),
    { id: 'recent', title: 'Newest calls', empty: 'No calls yet.' }),
    section('Test prompt', [testForm(keep.test)], { description: 'Goes through the same provider code as the chat function. It counts in the log as a panel test, not against a user.' }),
  )
  return [page('LLM usage', blocks, { description: 'The app calls /functions/v1/llm-proxy-chat with the user\'s JWT. The log keeps tokens, never text.' })]
}

async function setQuota(db: Sql, v: Values): Promise<{ errors?: Record<string, string>; text?: string }> {
  const errors: Record<string, string> = {}
  const user = String(v.user ?? '').trim()
  if (!UUID.test(user)) errors.user = 'Pick a user.'
  const n = (k: string, max: number) => {
    const x = Number(v[k])
    if (v[k] === null || v[k] === undefined || v[k] === '' || !Number.isInteger(x) || x < 0 || x > max) errors[k] = `Use a whole number from 0 to ${max}.`
    return x
  }
  const req = n('requests_per_day', 1000000), tok = n('tokens_per_day', 1000000000)
  const note = String(v.note ?? '').slice(0, 200)
  if (Object.keys(errors).length) return { errors }
  const [u] = await db`select email from auth.users where id = ${user}::uuid`
  if (!u) return { errors: { user: 'No user has this id.' } }
  await db`insert into plugin_llm_proxy.quotas (user_id, requests_per_day, tokens_per_day, note) values (${user}, ${req}, ${tok}, ${note})
    on conflict (user_id) do update set requests_per_day = excluded.requests_per_day, tokens_per_day = excluded.tokens_per_day,
      note = excluded.note, updated_at = now()`
  return { text: `Quota of ${u.email ?? user}: ${req} requests, ${tok} tokens per day` }
}

handler(async (ctx: Context) => {
  const { action, values: v, db } = ctx
  let extra: Extra = {}
  const top: Block[] = []
  switch (action) {
    case 'set_quota': {
      const r = await setQuota(db, v)
      if (r.errors) {
        if (ctx.target === 'edit_quota') {
          return answer(await draw(db, [modal('edit', 'Edit quota', [quotaForm(v, 'edit_quota')], { open: true })]), { errors: r.errors })
        }
        return answer(await draw(db, [], { quota: v }), { errors: r.errors })
      }
      extra = { toast: toast(r.text!), close: true }
      break
    }
    case 'edit': {
      const id = String(v.id ?? '')
      if (!UUID.test(id)) break
      const [l] = await db`select l.requests_per_day, l.tokens_per_day, coalesce(q.note, '') as note
        from plugin_llm_proxy.limits_of(${id}::uuid) l left join plugin_llm_proxy.quotas q on q.user_id = ${id}::uuid`
      top.push(modal('edit', 'Edit quota', [quotaForm({ user: id, ...l }, 'edit_quota')], { open: true }))
      break
    }
    case 'reset': {
      const id = String(v.id ?? '')
      const r = UUID.test(id) ? await db`delete from plugin_llm_proxy.quotas where user_id = ${id}::uuid` : { count: 0 }
      extra = { toast: r.count ? toast('The default limits apply again.') : toast('This user has no own quota.', 'warn') }
      break
    }
    case 'test': {
      const model = String(v.model ?? '')
      const prompt = String(v.prompt ?? '').trim()
      const max = Number(v.max_tokens ?? 256)
      const errors: Record<string, string> = {}
      if (!allowed().includes(model)) errors.model = 'Pick an allowed model.'
      if (!prompt || prompt.length > 4000) errors.prompt = 'Write a prompt of at most 4000 characters.'
      if (!Number.isInteger(max) || max < 1 || max > 1024) errors.max_tokens = 'Use 1 to 1024.'
      if (Object.keys(errors).length) return answer(await draw(db, [], { test: v }), { errors })
      const t0 = Date.now()
      const r = await call({ model, max_tokens: max, messages: [{ role: 'user', content: prompt }] }, 8000)
      const status = r.ok ? (r.stop_reason === 'refusal' ? 'refused' : 'ok') : 'error'
      await db`select plugin_llm_proxy.settle(null, ${r.model ?? model}, ${r.input_tokens}, ${r.output_tokens}, ${status}, ${r.error ?? ''}, ${Date.now() - t0}, false)`
      if (!r.ok) {
        top.push(alert(r.error ?? 'the call failed', 'danger', { title: 'The test failed' }))
        extra = { toast: toast('The test failed', 'danger') }
        return answer(await draw(db, top, { test: v }), extra)
      }
      const text = (r.content ?? []).filter((b) => b.type === 'text').map((b) => b.text).join('\n')
      top.push(card(`Answer of ${r.model} (${r.input_tokens} in, ${r.output_tokens} out, stop: ${r.stop_reason})`, {
        blocks: [code(text || '(no text)', { language: 'text' })],
      }))
      extra = { toast: toast('The provider answered') }
      return answer(await draw(db, top, { test: v }), extra)
    }
  }
  return answer(await draw(db, top), extra)
})
