// The panel pages of email-campaigns (a ui function: only the panel calls it, never a client).
//   campaigns  the list, and one campaign: texts per language, test mail, approval, pause, result
//   blocked    addresses that never get a campaign
import {
  alert, answer, button, card, code, field, form, handler, modal, opener, page, row, section, stats, table, toast,
  type Answer, type Block, type Context, type Sql, type Tone, type Values,
} from './ui.ts'
import { buildMessage, configProblems, isEmail, setting, Smtp, textProblems, unsubscribeURL } from './mail.ts'

type Extra = Omit<Answer, 'ui' | 'blocks'>
interface State { id?: number }

const NIL = '00000000-0000-0000-0000-000000000000'
const TONES: Record<string, Tone> = { draft: 'default', sending: 'info', paused: 'warn', done: 'ok', cancelled: 'danger' }
const str = (v: unknown) => String(v ?? '').trim()
const people = (n: number) => `${n} ${n === 1 ? 'person' : 'people'}`

// The audience, or why it cannot be counted (revenuecat-sync is missing).
async function audience(db: Sql, excludePremium: boolean): Promise<{ n: number; error: string }> {
  try {
    const [{ n }] = await db`select count(*)::int as n from plugin_email_campaigns.audience(${excludePremium})`
    return { n, error: '' }
  } catch (e) {
    return { n: 0, error: (e as Error).message }
  }
}

function setup(): Block[] {
  const p = configProblems()
  return p.length ? [alert(p.join(' '), 'warn', { title: 'Finish the setup before the first mail' })] : []
}

const campaignFields = (c: Values = {}) => [
  field.text('name', 'Name', { required: true, max_length: 120, default: c.name, help: 'Only you see it.' }),
  field.text('default_locale', 'Default language', { required: true, max_length: 2, default: c.default_locale ?? 'en', help: 'Two letters. People whose language has no text get this one.' }),
  field.toggle('exclude_premium', 'Leave out subscribers', { default: c.exclude_premium ?? true, help: 'Needs the plugin revenuecat-sync. It knows only the subscriptions RevenueCat has reported to it.' }),
]

async function list(db: Sql): Promise<Block[]> {
  const rows = await db`select c.id, c.name, c.status, c.created_at, count(r.id)::int as people,
      count(r.id) filter (where r.status = 'sent')::int as sent, count(r.id) filter (where r.status in ('failed', 'unknown'))::int as failed,
      count(r.unsubscribed_at)::int as unsubscribed
    from plugin_email_campaigns.campaigns c left join plugin_email_campaigns.recipients r on r.campaign_id = c.id
    group by c.id order by c.id desc limit 200`
  const all = await audience(db, false)
  return [page('Campaigns', [
    ...setup(),
    stats([{ label: 'People who agreed', value: all.n, help: 'With a confirmed address, not blocked.' }]),
    table([
      { key: 'name', label: 'Campaign' }, { key: 'status', label: 'Status', type: 'badge' }, { key: 'people', label: 'People', type: 'number' },
      { key: 'sent', label: 'Sent', type: 'number' }, { key: 'failed', label: 'Failed', type: 'number' },
      { key: 'unsubscribed', label: 'Unsubscribed', type: 'number' }, { key: 'created_at', label: 'Created', type: 'date' },
    ], rows.map((r) => ({ ...r, id: Number(r.id), status: { text: r.status, tone: TONES[r.status] } })), {
      id: 'campaigns', empty: 'No campaign yet.', row_actions: [{ label: 'Open', action: 'open' }],
    }),
    modal('new', 'New campaign', [form('new', 'create', campaignFields(), { submit: 'Create draft' })]),
  ], {
    description: 'A campaign goes only to users who agreed. You get a test mail first, and nothing goes out before you approve it.',
    actions: [opener('New campaign', 'new', { tone: 'primary' }), button('Check the mail server', 'check')],
  })]
}

async function texts(db: Sql, id: number) {
  return await db`select locale, subject, html from plugin_email_campaigns.texts where campaign_id = ${id} order by locale`
}

async function detail(db: Sql, id: number, edit?: string): Promise<Block[] | null> {
  const [c] = await db`select *, tested_hash <> '' and tested_hash = plugin_email_campaigns.content_hash(id) as tested from plugin_email_campaigns.campaigns where id = ${id}`
  if (!c) return null
  const back = button('All campaigns', 'back')
  const list = await texts(db, id)
  const title = { description: `Status: ${c.status}${c.approved_by ? `, approved by ${c.approved_by}` : ''}`, actions: [back] }

  if (c.status !== 'draft') {
    const [n] = await db`select count(*)::int as people, count(*) filter (where status in ('queued', 'sending'))::int as waiting,
        count(*) filter (where status = 'sent')::int as sent, count(*) filter (where status = 'failed')::int as failed,
        count(*) filter (where status = 'unknown')::int as unknown, count(*) filter (where status = 'skipped')::int as skipped,
        count(unsubscribed_at)::int as unsubscribed from plugin_email_campaigns.recipients where campaign_id = ${id}`
    const errors = await db`select status || ': ' || error as what, count(*)::int as n from plugin_email_campaigns.recipients
      where campaign_id = ${id} and error <> '' group by 1 order by 2 desc limit 20`
    const actions = [
      ...(c.status === 'sending' ? [button('Pause', 'pause')] : []),
      ...(c.status === 'paused' ? [button('Resume', 'resume', { tone: 'primary' })] : []),
      ...(c.status === 'sending' || c.status === 'paused' ? [button('Cancel the rest', 'cancel', { tone: 'danger', confirm: `Stop this campaign? ${people(n.waiting)} will not get it. Mails that are out stay out.` })] : []),
    ]
    return [page(c.name, [
      ...(c.pause_reason && c.status === 'paused' ? [alert(c.pause_reason, 'danger', { title: 'Paused' })] : []),
      ...(c.status === 'sending' ? setup() : []),
      stats([
        { label: 'People', value: n.people }, { label: 'Waiting', value: n.waiting }, { label: 'Sent', value: n.sent, tone: 'ok', help: 'The mail server took it.' },
        { label: 'Failed', value: n.failed, tone: n.failed ? 'danger' : 'default' },
        { label: 'Unknown', value: n.unknown, tone: n.unknown ? 'warn' : 'default', help: 'The connection broke. It may have arrived, so it is not sent again.' },
        { label: 'Skipped', value: n.skipped, help: 'Withdrew, subscribed or left before their turn.' }, { label: 'Unsubscribed', value: n.unsubscribed },
      ]),
      ...(actions.length ? [row(actions)] : []),
      ...(errors.length ? [table([{ key: 'what', label: 'Reason' }, { key: 'n', label: 'People', type: 'number' }], errors.map((e, i) => ({ ...e, id: i + 1 })), { title: 'Not sent' })] : []),
      ...list.map((t) => section(`${t.locale}: ${t.subject}`, [code(t.html, { language: 'html' })], { collapsible: true, collapsed: true })),
    ], title)]
  }

  const problems = list.flatMap((t) => textProblems(t.html).map((p) => `${t.locale}: ${p}`))
  if (!list.some((t) => t.locale === c.default_locale)) problems.push(`The default language ${c.default_locale} has no text.`)
  const aud = await audience(db, c.exclude_premium)
  const missing = [...configProblems(), ...problems]
  const cur = list.find((t) => t.locale === edit)
  return [page(c.name, [
    ...setup(),
    ...(problems.length ? [alert(problems.join(' '), 'warn', { title: 'Fix the texts' })] : []),
    section('1. Texts', [
      table([{ key: 'locale', label: 'Language' }, { key: 'subject', label: 'Subject' }, { key: 'size', label: 'Characters', type: 'number' }],
        list.map((t) => ({ id: t.locale, locale: t.locale, subject: t.subject, size: t.html.length })), {
          id: 'texts', empty: 'No text yet.',
          row_actions: [{ label: 'Edit', action: 'edit' }, { label: 'Delete', action: 'delete_text', tone: 'danger', confirm: 'Delete this text?' }],
        }),
      form(`text${edit ?? ''}`, 'save_text', [
        field.text('locale', 'Language', { required: true, max_length: 2, default: cur?.locale ?? c.default_locale, help: 'Two letters, such as en or tr. Saving replaces the text of that language.' }),
        field.text('subject', 'Subject', { required: true, max_length: 200, default: cur?.subject }),
        field.textarea('html', 'HTML', { required: true, rows: 12, max_length: 45000, default: cur?.html, help: 'Needs {{unsubscribe_url}} and {{sender_address}}. The plain text part is made from it.' }),
      ], { submit: 'Save text' }),
    ]),
    section('2. Test mail', [
      c.tested ? alert(`This version was sent to ${c.tested_to}.`, 'ok') : alert('This version has not been tested yet.', 'info'),
      ...(missing.length ? [] : [form('test', 'test', [field.text('to', 'Send every language to', { required: true, default: setting('test_address') || undefined })], { submit: 'Send test mail' })]),
    ]),
    section('3. Approve and send', [
      aud.error ? alert(aud.error, 'danger') : card(`${people(aud.n)} will get this campaign`, {
        text: `At most ${setting('per_minute')} per minute and ${setting('per_day')} per 24 hours. Consent is checked again before each mail.`,
      }),
      ...(c.tested && !missing.length && !aud.error && aud.n ? [button(`Send to ${people(aud.n)}`, 'approve', { tone: 'primary', values: { expected: aud.n }, confirm: `Send "${c.name}" to ${people(aud.n)}? A mail that is out cannot be called back.` })] : []),
    ]),
    section('Settings', [
      form('campaign', 'save_campaign', campaignFields(c), { submit: 'Save' }),
      button('Delete draft', 'delete', { tone: 'danger', confirm: 'Delete this draft and its texts?' }),
    ], { collapsible: true, collapsed: true }),
  ], title)]
}

function readCampaign(v: Values): { errors: Record<string, string>; name: string; locale: string; premium: boolean } {
  const name = str(v.name), locale = str(v.default_locale).toLowerCase()
  const errors: Record<string, string> = {}
  if (!name || name.length > 120) errors.name = 'Give it a name of at most 120 characters.'
  if (!/^[a-z]{2}$/.test(locale)) errors.default_locale = 'Two letters, such as en or tr.'
  return { errors, name, locale, premium: v.exclude_premium !== false }
}

async function sendTest(db: Sql, id: number, to: string): Promise<number> {
  const [{ hash }] = await db`select plugin_email_campaigns.content_hash(${id}) as hash`
  const list = await texts(db, id)
  const smtp = await Smtp.open()
  try {
    for (const t of list) {
      await smtp.send(setting('from_email'), to, buildMessage({ to, subject: `[TEST ${t.locale}] ${t.subject}`, html: t.html, unsubscribe: await unsubscribeURL(db, 0, NIL, t.locale) }))
    }
  } finally {
    smtp.close()
  }
  await db`update plugin_email_campaigns.campaigns set tested_hash = ${hash}, tested_to = ${to} where id = ${id} and status = 'draft'`
  return list.length
}

async function campaigns(ctx: Context<State>): Promise<Answer> {
  const { action, values: v, db } = ctx
  let id = ctx.state?.id
  let edit: string | undefined
  let extra: Extra = {}
  const isDraft = async () => {
    const [c] = await db`select 1 from plugin_email_campaigns.campaigns where id = ${id ?? 0} and status = 'draft'`
    if (!c) throw new Error('Only a draft can be changed.')
  }
  switch (action) {
    case null: break
    case 'open': id = Number(v.id) || 0; break
    case 'back': id = undefined; break
    case 'check': {
      const p = configProblems()
      if (p.length) { extra = { toast: toast(p.join(' '), 'warn') }; break }
      try {
        (await Smtp.open()).close()
        extra = { toast: toast('The mail server accepts the sign-in. No mail was sent.') }
      } catch (e) {
        extra = { toast: toast((e as Error).message, 'danger') }
      }
      break
    }
    case 'create': {
      const c = readCampaign(v)
      if (Object.keys(c.errors).length) { extra = { errors: c.errors }; break }
      const [r] = await db`insert into plugin_email_campaigns.campaigns (name, default_locale, exclude_premium) values (${c.name}, ${c.locale}, ${c.premium}) returning id`
      id = Number(r.id)
      extra = { close: true, toast: toast('Draft created') }
      break
    }
    case 'save_campaign': {
      await isDraft()
      const c = readCampaign(v)
      if (Object.keys(c.errors).length) { extra = { errors: c.errors }; break }
      await db`update plugin_email_campaigns.campaigns set name = ${c.name}, default_locale = ${c.locale}, exclude_premium = ${c.premium} where id = ${id!} and status = 'draft'`
      extra = { toast: toast('Saved') }
      break
    }
    case 'edit': edit = str(v.id); break
    case 'save_text': {
      await isDraft()
      const locale = str(v.locale).toLowerCase(), subject = str(v.subject), html = str(v.html)
      const errors: Record<string, string> = {}
      if (!/^[a-z]{2}$/.test(locale)) errors.locale = 'Two letters, such as en or tr.'
      if (!subject || subject.length > 200 || /[\r\n]/.test(subject)) errors.subject = 'One line of at most 200 characters.'
      if (!html || html.length > 45000) errors.html = 'At most 45,000 characters.'
      else if (textProblems(html).length) errors.html = textProblems(html).join(' ')
      if (Object.keys(errors).length) { extra = { errors }; break }
      await db`insert into plugin_email_campaigns.texts (campaign_id, locale, subject, html) values (${id!}, ${locale}, ${subject}, ${html})
        on conflict (campaign_id, locale) do update set subject = excluded.subject, html = excluded.html`
      edit = locale
      extra = { toast: toast(`Saved the text for ${locale}`) }
      break
    }
    case 'delete_text':
      await isDraft()
      await db`delete from plugin_email_campaigns.texts where campaign_id = ${id!} and locale = ${str(v.id)}`
      extra = { toast: toast('Deleted') }
      break
    case 'test': {
      await isDraft()
      const to = str(v.to)
      if (!isEmail(to)) { extra = { errors: { to: 'Enter one e-mail address.' } }; break }
      const list = await texts(db, id!)
      if (configProblems().length || !list.length || list.some((t) => textProblems(t.html).length)) throw new Error('Finish the setup and the texts first.')
      try {
        extra = { toast: toast(`Sent ${await sendTest(db, id!, to)} test mail(s) to ${to}`) }
      } catch (e) {
        extra = { toast: toast(`Not sent: ${(e as Error).message}`, 'danger') }
      }
      break
    }
    case 'approve': {
      await isDraft()
      const list = await texts(db, id!)
      if (configProblems().length || list.some((t) => textProblems(t.html).length)) throw new Error('Finish the setup and the texts first.')
      try {
        const [{ n }] = await db`select plugin_email_campaigns.approve(${id!}, ${Number(v.expected) || 0}, ${ctx.user.name}) as n`
        extra = { toast: toast(`Sending to ${people(n)}`) }
      } catch (e) {
        extra = { toast: toast((e as Error).message, 'danger') }
      }
      break
    }
    case 'pause':
      await db`update plugin_email_campaigns.campaigns set status = 'paused', pause_reason = '' where id = ${id ?? 0} and status = 'sending'`
      break
    case 'resume':
      await db`update plugin_email_campaigns.campaigns set status = 'sending', pause_reason = '' where id = ${id ?? 0} and status = 'paused'`
      break
    case 'cancel':
      await db.begin(async (tx) => {
        const r = await tx`update plugin_email_campaigns.campaigns set status = 'cancelled', finished_at = now() where id = ${id ?? 0} and status in ('sending', 'paused')`
        if (r.count) await tx`update plugin_email_campaigns.recipients set status = 'skipped', error = 'the campaign was cancelled' where campaign_id = ${id ?? 0} and status = 'queued'`
      })
      break
    case 'delete':
      await isDraft()
      await db`delete from plugin_email_campaigns.campaigns where id = ${id!} and status = 'draft'`
      id = undefined
      extra = { toast: toast('Draft deleted') }
      break
    default: throw new Error(`Unknown action ${action}.`)
  }
  const blocks = id ? await detail(db, id, edit) : null
  if (!blocks) id = undefined
  const [running] = id ? await db`select 1 from plugin_email_campaigns.campaigns where id = ${id} and status = 'sending'` : []
  return answer(blocks ?? await list(db), { ...extra, state: id ? { id } : {}, ...(running ? { refresh: 15 } : {}) })
}

async function blockedPage(ctx: Context): Promise<Answer> {
  const { action, values: v, db } = ctx
  let extra: Extra = {}
  const email = str(v.email)
  if (action === 'block' || action === 'unblock') {
    if (!isEmail(email)) extra = { errors: { email: 'Enter one e-mail address.' } }
    else if (action === 'block') {
      const reason = ['bounce', 'complaint', 'request'].includes(str(v.reason)) ? str(v.reason) : 'request'
      await db`insert into plugin_email_campaigns.blocked (email_hash, reason) values (plugin_email_campaigns.email_hash(${email}), ${reason}) on conflict do nothing`
      extra = { toast: toast('Blocked') }
    } else {
      const r = await db`delete from plugin_email_campaigns.blocked where email_hash = plugin_email_campaigns.email_hash(${email})`
      extra = { toast: r.count ? toast('Unblocked') : toast('This address is not blocked.', 'warn') }
    }
  }
  const rows = await db`select reason, count(*)::int as n, max(created_at) as last from plugin_email_campaigns.blocked group by reason order by reason`
  return answer([page('Blocked addresses', [
    table([{ key: 'reason', label: 'Reason' }, { key: 'n', label: 'Addresses', type: 'number' }, { key: 'last', label: 'Last added', type: 'date' }],
      rows.map((r) => ({ ...r, id: r.reason })), { empty: 'No address is blocked.' }),
    section('Block an address', [form('block', 'block', [
      field.text('email', 'E-mail', { required: true, max_length: 254 }),
      field.select('reason', 'Reason', [{ value: 'request', label: 'The person asked' }, { value: 'complaint', label: 'Marked as spam' }, { value: 'bounce', label: 'Mail came back' }], { default: 'request' }),
    ], { submit: 'Block' })]),
    section('Unblock an address', [form('unblock', 'unblock', [field.text('email', 'E-mail', { required: true, max_length: 254 })], { submit: 'Unblock' })]),
  ], { description: 'These addresses never get a campaign, even with consent. Only a hash is stored, so the list shows no addresses.' })], extra)
}

handler((ctx) => ctx.page === 'blocked' ? blockedPage(ctx) : campaigns(ctx as Context<State>))
