// The panel pages of app-config (a ui function: only the panel calls it, never a client).
//   flags   an editable table of feature flags: toggle, rollout percent, add, delete
//   config  config values: add, edit, delete, with the value as JSON
import {
  answer, empty, field, form, handler, modal, opener, page, stats, table, toast,
  type Answer, type Block, type Context, type Sql,
} from './ui.ts'

const NAME = /^[A-Za-z0-9_.-]{1,64}$/
type Extra = Omit<Answer, 'ui' | 'blocks'>

function flagForm(): Block {
  return form('flag', 'add_flag', [
    field.text('name', 'Name', { required: true, max_length: 64, help: 'Letters, digits, _ . - (at most 64).' }),
    field.toggle('enabled', 'Enabled'),
    field.number('rollout_percent', 'Rollout percent', { min: 0, max: 100, step: 1, default: 100, help: 'The share of users and devices that get the flag.' }),
    field.textarea('description', 'Description', { rows: 2, max_length: 500 }),
  ], { submit: 'Add flag', cancel: 'Cancel' })
}

async function flags(db: Sql, open = false): Promise<Block[]> {
  const rows = await db`select name, enabled, rollout_percent, description, updated_at from plugin_app_config.flags order by name`
  const on = rows.filter((r) => r.enabled).length
  return [page('Flags', [
    stats([{ label: 'Flags', value: rows.length }, { label: 'Enabled', value: on, tone: on ? 'ok' : 'default' }]),
    rows.length
      ? table([
        { key: 'name', label: 'Name', type: 'code' },
        { key: 'enabled', label: 'Enabled', type: 'boolean', editable: true },
        { key: 'rollout_percent', label: 'Rollout %', type: 'number', editable: true, min: 0, max: 100, step: 1 },
        { key: 'description', label: 'Description' },
        { key: 'updated_at', label: 'Updated', type: 'date' },
      ], rows.map((r) => ({ id: r.name, ...r })), {
        id: 'flags', edit_action: 'edit_flag',
        row_actions: [{ label: 'Delete', action: 'delete_flag', tone: 'danger', confirm: 'Delete this flag? Apps stop seeing it at their next config fetch.' }],
      })
      : empty('No flags yet', { text: 'A flag turns a feature on for a share of users.', action: { type: 'button', label: 'Add flag', opens: 'add-flag' } }),
    modal('add-flag', 'Add a flag', [flagForm()], { open }),
  ], {
    description: 'Changes reach apps at their next config fetch (the answer is cached for 60 seconds).',
    actions: [opener('Add flag', 'add-flag', { tone: 'primary' })],
  })]
}

function configForm(edit?: { key: string; value: unknown; description: string }): Block {
  if (edit) {
    return form('config-edit', 'save_config', [
      field.json('value', 'Value (JSON)', { required: true, rows: 8, default: edit.value }),
      field.textarea('description', 'Description', { rows: 2, max_length: 500, default: edit.description }),
    ], { submit: 'Save', cancel: 'Cancel', values: { key: edit.key } })
  }
  return form('config-add', 'save_config', [
    field.text('key', 'Key', { required: true, max_length: 64, help: 'Letters, digits, _ . - (at most 64).' }),
    field.json('value', 'Value (JSON)', { required: true, rows: 6, placeholder: '{"max_upload_mb": 25}' }),
    field.textarea('description', 'Description', { rows: 2, max_length: 500 }),
  ], { submit: 'Add value', cancel: 'Cancel' })
}

async function config(db: Sql, open?: 'add' | { key: string; value: unknown; description: string }): Promise<Block[]> {
  const rows = await db`select key, value, description, updated_at from plugin_app_config.config order by key`
  return [page('Config', [
    rows.length
      ? table([
        { key: 'key', label: 'Key', type: 'code' }, { key: 'value', label: 'Value', type: 'code' },
        { key: 'description', label: 'Description' }, { key: 'updated_at', label: 'Updated', type: 'date' },
      ], rows.map((r) => ({ id: r.key, ...r, value: JSON.stringify(r.value) })), {
        id: 'config',
        row_actions: [
          { label: 'Edit', action: 'edit_config' },
          { label: 'Delete', action: 'delete_config', tone: 'danger', confirm: 'Delete this config value? Apps stop seeing it at their next config fetch.' },
        ],
      })
      : empty('No config values yet', { text: 'A config value is any JSON the app reads at start.', action: { type: 'button', label: 'Add value', opens: 'add-config' } }),
    modal('add-config', 'Add a config value', [configForm()], { open: open === 'add' }),
    ...(typeof open === 'object' ? [modal('edit-config', `Edit ${open.key}`, [configForm(open)], { open: true })] : []),
  ], { actions: [opener('Add value', 'add-config', { tone: 'primary' })] })]
}

async function flagsPage(ctx: Context): Promise<Answer> {
  const { action, values: v, db } = ctx
  let extra: Extra = {}
  switch (action) {
    case 'add_flag': {
      const errors: Record<string, string> = {}
      const name = String(v.name ?? '').trim()
      const pct = v.rollout_percent === null || v.rollout_percent === undefined ? 100 : v.rollout_percent
      if (!NAME.test(name)) errors.name = 'Use 1 to 64 letters, digits, _ . or -.'
      if (typeof pct !== 'number' || !Number.isInteger(pct) || pct < 0 || pct > 100) errors.rollout_percent = 'Enter a whole number from 0 to 100.'
      const desc = String(v.description ?? '')
      if (desc.length > 500) errors.description = 'At most 500 characters.'
      if (!errors.name) {
        const [dup] = await db`select 1 from plugin_app_config.flags where name = ${name}`
        if (dup) errors.name = 'A flag of this name exists.'
      }
      if (Object.keys(errors).length) return answer(await flags(db, true), { errors })
      await db`insert into plugin_app_config.flags (name, enabled, rollout_percent, description) values (${name}, ${v.enabled === true}, ${pct as number}, ${desc})`
      extra = { toast: toast(`Added flag ${name}`) }
      break
    }
    case 'edit_flag': {
      const name = String(v.id ?? '')
      if (v.column === 'enabled') {
        await db`update plugin_app_config.flags set enabled = ${v.value === true}, updated_at = now() where name = ${name}`
        extra = { toast: toast(`${name} is ${v.value === true ? 'on' : 'off'}`) }
      } else if (v.column === 'rollout_percent') {
        const pct = v.value
        if (typeof pct !== 'number' || !Number.isInteger(pct) || pct < 0 || pct > 100) {
          extra = { toast: toast('Rollout percent must be a whole number from 0 to 100.', 'danger') }
        } else {
          await db`update plugin_app_config.flags set rollout_percent = ${pct}, updated_at = now() where name = ${name}`
          extra = { toast: toast(`${name} rolls out to ${pct}%`) }
        }
      } else {
        extra = { toast: toast('This column cannot change here.', 'danger') }
      }
      break
    }
    case 'delete_flag': {
      const r = await db`delete from plugin_app_config.flags where name = ${String(v.id ?? '')}`
      extra = { toast: r.count ? toast(`Deleted flag ${v.id}`) : toast('No such flag.', 'warn') }
      break
    }
  }
  return answer(await flags(db), extra)
}

async function configPage(ctx: Context): Promise<Answer> {
  const { action, values: v, db } = ctx
  let extra: Extra = {}
  switch (action) {
    case 'edit_config': {
      const [row] = await db`select key, value, description from plugin_app_config.config where key = ${String(v.id ?? '')}`
      if (!row) return answer(await config(db), { toast: toast('No such config value.', 'warn') })
      return answer(await config(db, { key: row.key, value: row.value, description: row.description }))
    }
    case 'save_config': {
      const errors: Record<string, string> = {}
      const key = String(v.key ?? '').trim()
      const editing = ctx.target === 'config-edit'
      if (!NAME.test(key)) errors.key = 'Use 1 to 64 letters, digits, _ . or -.'
      if (v.value === null || v.value === undefined) errors.value = 'Enter a JSON value, for example 25, "text" or {"a": 1}.'
      else if (JSON.stringify(v.value).length > 16384) errors.value = 'The value is larger than 16 KB.'
      const desc = String(v.description ?? '')
      if (desc.length > 500) errors.description = 'At most 500 characters.'
      if (!editing && !errors.key) {
        const [dup] = await db`select 1 from plugin_app_config.config where key = ${key}`
        if (dup) errors.key = 'A value with this key exists: edit it in the table.'
      }
      if (Object.keys(errors).length) {
        const reopen = editing ? { key, value: v.value ?? null, description: desc } : 'add' as const
        return answer(await config(db, reopen), { errors })
      }
      await db`insert into plugin_app_config.config (key, value, description) values (${key}, ${db.json(v.value as Parameters<typeof db.json>[0])}, ${desc})
        on conflict (key) do update set value = excluded.value, description = excluded.description, updated_at = now()`
      extra = { toast: toast(`Saved ${key}`), close: true }
      break
    }
    case 'delete_config': {
      const r = await db`delete from plugin_app_config.config where key = ${String(v.id ?? '')}`
      extra = { toast: r.count ? toast(`Deleted ${v.id}`) : toast('No such config value.', 'warn') }
      break
    }
  }
  return answer(await config(db), extra)
}

handler((ctx) => {
  if (ctx.page === 'flags') return flagsPage(ctx)
  if (ctx.page === 'config') return configPage(ctx)
  return [page('Unknown page', [{ type: 'alert', level: 'danger', text: `This function has no page ${ctx.page}.` }])]
})

