// kilerstack plugin UI SDK, component catalog version 1 (docs/plugins.md, "Server-driven pages").
//
// A ui function answers the panel with a tree of plain JSON blocks. This file gives TypeScript types for
// every component, small builders that return that JSON, and handler(), which wraps Deno.serve.
//
// Function directories are standalone: copy this file next to index.ts (kilerstack plugin new does it).
//
//   import { answer, button, handler, page, table, toast } from './ui.ts'
//
//   handler(async ({ action, db }) => {
//     const rows = await db`select id, name from plugin_demo.items order by id`
//     const blocks = [page('Items', [table([{ key: 'name' }], rows), button('Say hello', 'hello')])]
//     return action === 'hello' ? answer(blocks, { toast: toast('Hello') }) : blocks
//   })
//
// The wire format is plain JSON; a function can answer it without this file. The panel validates every
// answer against the catalog: an unknown component or key shows as an error box in its place.
import postgres from 'npm:postgres@3.4.5'

// ---------- types ----------

export type Tone = 'default' | 'info' | 'ok' | 'warn' | 'danger'
export type ButtonTone = 'primary' | 'default' | 'danger'
export type Level = 'info' | 'warn' | 'danger' | 'ok'
/** Extra values a button or form sends with its action. Keys: [A-Za-z0-9_-]{1,64}. */
export type Values = Record<string, unknown>
export type Scalar = string | number | boolean | null

interface Base {
  /** [A-Za-z0-9_-]{1,64}; sent as `target` with the actions of the block. */
  id?: string
}

// layout
export interface PageBlock extends Base { type: 'page'; title: string; description?: string; actions?: ActionBlock[]; blocks?: Block[] }
export interface SectionBlock extends Base { type: 'section'; title?: string; description?: string; collapsible?: boolean; collapsed?: boolean; blocks?: Block[] }
export interface StackBlock extends Base { type: 'stack'; direction?: 'row' | 'column'; gap?: 'sm' | 'md' | 'lg'; blocks?: Block[] }
export interface GridBlock extends Base { type: 'grid'; columns?: number; blocks?: Block[] }
export interface Tab { id: string; label: string; blocks?: Block[] }
/** Without action the panel switches tabs itself; with action a click sends {tab: id}. */
export interface TabsBlock extends Base { type: 'tabs'; id: string; tabs: Tab[]; active?: string; action?: string }
export interface ModalBlock extends Base { type: 'modal'; id: string; title: string; open?: boolean; blocks?: Block[] }
export interface DividerBlock extends Base { type: 'divider' }
// display
export interface StatItem { label: string; value?: Scalar; help?: string; tone?: Tone }
export interface StatBlock extends Base, StatItem { type: 'stat' }
export interface StatsBlock extends Base { type: 'stats'; items: StatItem[] }
export interface CardBlock extends Base { type: 'card'; title?: string; text?: string; blocks?: Block[]; actions?: ActionBlock[] }
export interface BadgeBlock extends Base { type: 'badge'; text: string; tone?: Tone }
export interface AlertBlock extends Base { type: 'alert'; text: string; title?: string; level?: Level }
/** The safe subset: headings, lists, code, bold, italic, links (https and panel paths). */
export interface MarkdownBlock extends Base { type: 'markdown'; text: string }
export interface CodeBlock extends Base { type: 'code'; text: string; language?: string; copy?: boolean }
export interface JsonBlock extends Base { type: 'json'; value: unknown; title?: string; collapsed?: boolean }
export interface EmptyBlock extends Base { type: 'empty'; title: string; text?: string; action?: ButtonBlock | LinkBlock }
// data
export type ColumnType = 'text' | 'number' | 'date' | 'badge' | 'boolean' | 'code'
export interface Column {
  key: string
  label?: string
  type?: ColumnType
  /** Edit in place; a change sends edit_action with {id, column, value}. */
  editable?: boolean
  editor?: 'text' | 'number' | 'toggle' | 'select'
  options?: Option[]
  min?: number
  max?: number
  step?: number
}
/** A row: `id` (needed for row actions, editing and selection) and one value per column key. */
export type Row = { id?: string | number } & Record<string, Scalar | { text: string; tone?: Tone } | undefined>
export interface RowAction { label: string; action: string; tone?: ButtonTone; confirm?: string }
/** Server paging: Prev and Next send action with {page, page_size}. */
export interface Paging { page: number; page_size?: number; total?: number; has_more?: boolean; action: string }
export interface TableBlock extends Base {
  type: 'table'
  title?: string
  columns: Column[]
  rows?: Row[]
  paging?: Paging
  /** Each sends its action with {id}. */
  row_actions?: RowAction[]
  edit_action?: string
  selectable?: boolean
  /** Each sends its action with {ids: [...]} (the checked rows). */
  bulk_actions?: RowAction[]
  empty?: string
}
export interface Point { x: string | number; y: number }
export interface Series { name: string; points: Point[] }
export interface ChartBlock extends Base { type: 'chart'; kind: 'line' | 'bar'; title: string; series: Series[]; x_label?: string; y_label?: string }
export interface LogLine { time?: string; text: string; level?: 'debug' | 'info' | 'warn' | 'error' }
export interface LogBlock extends Base { type: 'log'; title?: string; lines: LogLine[] }
// form
export type Option = string | { value: string; label?: string }
export type FieldType = 'text' | 'textarea' | 'number' | 'select' | 'toggle' | 'date' | 'datetime' | 'user' | 'secret' | 'json'
export interface Field {
  name: string
  type: FieldType
  label: string
  help?: string
  required?: boolean
  default?: unknown
  placeholder?: string
  disabled?: boolean
  /** number */
  min?: number
  max?: number
  step?: number
  /** select */
  options?: Option[]
  multiple?: boolean
  /** textarea, json */
  rows?: number
  /** text, textarea */
  max_length?: number
}
/** Submit sends action with the field values (and `values`). `errors` of the answer show next to the fields. */
export interface FormBlock extends Base { type: 'form'; id: string; action: string; fields: Field[]; submit?: string; cancel?: string; values?: Values }
// action
export interface ButtonBlock extends Base { type: 'button'; label: string; action?: string; values?: Values; tone?: ButtonTone; confirm?: string; opens?: string; disabled?: boolean }
export interface ConfirmBlock extends Base { type: 'confirm'; id: string; title: string; text?: string; action: string; values?: Values; confirm_label?: string; tone?: ButtonTone }
/** href: a panel path (/...) or https to a host of ui.allow_links; page: another page of this plugin. */
export interface LinkBlock extends Base { type: 'link'; label: string; href?: string; page?: string }
/** The action answers {download: {filename, mime, text}}. */
export interface DownloadBlock extends Base { type: 'download'; label: string; action: string; values?: Values }

export type ActionBlock = ButtonBlock | LinkBlock | DownloadBlock
export type Block =
  | PageBlock | SectionBlock | StackBlock | GridBlock | TabsBlock | ModalBlock | DividerBlock
  | StatBlock | StatsBlock | CardBlock | BadgeBlock | AlertBlock | MarkdownBlock | CodeBlock | JsonBlock | EmptyBlock
  | TableBlock | ChartBlock | LogBlock | FormBlock | ButtonBlock | ConfirmBlock | LinkBlock | DownloadBlock

export interface Toast { tone?: Tone; text: string }
export interface Download { filename: string; mime: 'text/plain' | 'text/csv' | 'application/json'; text: string }

/** The answer of a ui function. */
export interface Answer {
  ui: 1
  blocks?: Block[]
  /** Kept in the page (signed by the server) and sent back with the next call. At most 8 KB. */
  state?: unknown
  toast?: Toast
  /** Seconds, 3 to 300: the panel calls again (no action) while the page is visible. */
  refresh?: number
  /** Another page id of this plugin. */
  redirect?: string
  /** Close the open dialogs. */
  close?: boolean
  /** Field name -> message, shown next to the field of the form that was sent. */
  errors?: Record<string, string>
  download?: Download
}

/** What the panel sends. */
export interface Request {
  ui: 1
  page: string
  action: string | null
  values: Values
  state: unknown
  target: string | null
  user: { name: string; kind: string }
}

export type Sql = ReturnType<typeof postgres>

export interface Context<S = unknown> {
  page: string
  /** null when the panel only shows the page. Treat action and values as input from the panel user: check them. */
  action: string | null
  values: Values
  state: S | null
  target: string | null
  user: { name: string; kind: string }
  /** The plugin login (SUPABASE_DB_URL), opened on first use. */
  db: Sql
}

// ---------- builders: they return the plain JSON ----------

type Rest<T, K extends keyof T> = Partial<Omit<T, 'type' | K>>

export const page = (title: string, blocks: Block[], o: Rest<PageBlock, 'title' | 'blocks'> = {}): PageBlock => ({ type: 'page', title, ...o, blocks })
export const section = (title: string, blocks: Block[], o: Rest<SectionBlock, 'title' | 'blocks'> = {}): SectionBlock => ({ type: 'section', title, ...o, blocks })
export const stack = (blocks: Block[], o: Rest<StackBlock, 'blocks'> = {}): StackBlock => ({ type: 'stack', ...o, blocks })
export const row = (blocks: Block[], o: Rest<StackBlock, 'blocks' | 'direction'> = {}): StackBlock => ({ type: 'stack', direction: 'row', ...o, blocks })
export const grid = (columns: number, blocks: Block[], o: Rest<GridBlock, 'columns' | 'blocks'> = {}): GridBlock => ({ type: 'grid', columns, ...o, blocks })
export const tabs = (id: string, items: Tab[], o: Rest<TabsBlock, 'id' | 'tabs'> = {}): TabsBlock => ({ type: 'tabs', id, tabs: items, ...o })
export const modal = (id: string, title: string, blocks: Block[], o: Rest<ModalBlock, 'id' | 'title' | 'blocks'> = {}): ModalBlock => ({ type: 'modal', id, title, ...o, blocks })
export const divider = (): DividerBlock => ({ type: 'divider' })

export const stat = (label: string, value: Scalar, o: Rest<StatBlock, 'label' | 'value'> = {}): StatBlock => ({ type: 'stat', label, value, ...o })
export const stats = (items: StatItem[], o: Rest<StatsBlock, 'items'> = {}): StatsBlock => ({ type: 'stats', items, ...o })
export const card = (title: string, o: Rest<CardBlock, 'title'> = {}): CardBlock => ({ type: 'card', title, ...o })
export const badge = (text: string, tone?: Tone): BadgeBlock => (tone ? { type: 'badge', text, tone } : { type: 'badge', text })
export const alert = (text: string, level: Level = 'info', o: Rest<AlertBlock, 'text' | 'level'> = {}): AlertBlock => ({ type: 'alert', text, level, ...o })
export const markdown = (text: string): MarkdownBlock => ({ type: 'markdown', text })
export const code = (text: string, o: Rest<CodeBlock, 'text'> = {}): CodeBlock => ({ type: 'code', text, ...o })
export const json = (value: unknown, o: Rest<JsonBlock, 'value'> = {}): JsonBlock => ({ type: 'json', value: value ?? null, ...o })
export const empty = (title: string, o: Rest<EmptyBlock, 'title'> = {}): EmptyBlock => ({ type: 'empty', title, ...o })

/** rows: objects with an id and one value per column key; other keys are dropped (the panel refuses them). */
export function table(columns: Column[], rows: Record<string, unknown>[], o: Rest<TableBlock, 'columns' | 'rows'> = {}): TableBlock {
  const keys = new Set(columns.map((c) => c.key))
  const clean = rows.map((r) => {
    const out: Row = {}
    for (const [k, v] of Object.entries(r)) if (k === 'id' || keys.has(k)) out[k] = cell(v)
    return out
  })
  return { type: 'table', columns, ...o, rows: clean }
}

/** A database value as a table cell: dates as ISO text, bigints as numbers or text, objects as JSON text. */
function cell(v: unknown): Row[string] {
  if (v === undefined || v === null) return null
  if (v instanceof Date) return v.toISOString()
  if (typeof v === 'bigint') return Number.isSafeInteger(Number(v)) ? Number(v) : v.toString()
  if (typeof v === 'object') {
    const o = v as Record<string, unknown>
    if (typeof o.text === 'string' && Object.keys(o).every((k) => k === 'text' || k === 'tone')) return o as { text: string; tone?: Tone }
    return JSON.stringify(v)
  }
  return v as Scalar
}

export const chart = (kind: 'line' | 'bar', title: string, series: Series[], o: Rest<ChartBlock, 'kind' | 'title' | 'series'> = {}): ChartBlock =>
  ({ type: 'chart', kind, title, series, ...o })
export const log = (lines: LogLine[], o: Rest<LogBlock, 'lines'> = {}): LogBlock => ({ type: 'log', ...o, lines })

export const form = (id: string, action: string, fields: Field[], o: Rest<FormBlock, 'id' | 'action' | 'fields'> = {}): FormBlock =>
  ({ type: 'form', id, action, ...o, fields })

type FieldOpt = Partial<Omit<Field, 'name' | 'type' | 'label'>>
const mk = (type: FieldType) => (name: string, label: string, o: FieldOpt = {}): Field => ({ name, type, label, ...o })
/** field.text('title', 'Title', {required: true}) and so on, one per field type. */
export const field = {
  text: mk('text'),
  textarea: mk('textarea'),
  number: mk('number'),
  select: (name: string, label: string, options: Option[], o: FieldOpt = {}): Field => ({ name, type: 'select', label, options, ...o }),
  toggle: mk('toggle'),
  date: mk('date'),
  datetime: mk('datetime'),
  /** A user picker when the plugin may read auth.users; otherwise a uuid field. */
  user: mk('user'),
  /** Write-only: the panel never shows a value. */
  secret: mk('secret'),
  /** Any JSON; the panel checks that it parses. */
  json: mk('json'),
}

export const button = (label: string, action: string, o: Rest<ButtonBlock, 'label' | 'action'> = {}): ButtonBlock => ({ type: 'button', label, action, ...o })
/** A button that opens a modal or confirm block of the page. */
export const opener = (label: string, opens: string, o: Rest<ButtonBlock, 'label' | 'opens' | 'action'> = {}): ButtonBlock => ({ type: 'button', label, opens, ...o })
export const confirm = (id: string, title: string, action: string, o: Rest<ConfirmBlock, 'id' | 'title' | 'action'> = {}): ConfirmBlock =>
  ({ type: 'confirm', id, title, action, ...o })
export const link = (label: string, href: string): LinkBlock => ({ type: 'link', label, href })
export const pageLink = (label: string, pageId: string): LinkBlock => ({ type: 'link', label, page: pageId })
export const download = (label: string, action: string, values?: Values): DownloadBlock =>
  (values ? { type: 'download', label, action, values } : { type: 'download', label, action })

export const toast = (text: string, tone: Tone = 'ok'): Toast => ({ tone, text })

/** An answer from blocks and the extras. */
export const answer = (blocks: Block[], extra: Omit<Answer, 'ui' | 'blocks'> = {}): Answer => ({ ui: 1, ...extra, blocks })

// ---------- handler ----------

let sql: Sql | undefined
function db(): Sql {
  const url = Deno.env.get('SUPABASE_DB_URL')
  if (!url) throw new Error('SUPABASE_DB_URL is not set (only plugin functions get it)')
  sql ??= postgres(url, { max: 2, prepare: false, idle_timeout: 20 })
  return sql
}

function reply(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

/** Checks the basic shape the panel needs; the panel checks the rest. */
function checkShape(a: Answer): string | null {
  if (!a || typeof a !== 'object' || Array.isArray(a)) return 'the answer must be an object'
  if (a.ui !== 1) return 'the answer needs ui: 1'
  if (a.blocks !== undefined && !Array.isArray(a.blocks)) return 'blocks must be a list'
  for (const b of a.blocks ?? []) if (!b || typeof b !== 'object' || typeof (b as { type?: unknown }).type !== 'string') return 'every block needs a type'
  return null
}

export type Result = Answer | Block[]
export type Handler<S> = (ctx: Context<S>) => Result | Promise<Result>

/**
 * The request handler of a ui function: parses the call of the panel, runs fn, checks the shape and
 * answers JSON. A thrown error becomes an error box and a toast (the message, never a stack).
 */
export function respond<S = unknown>(fn: Handler<S>): (req: globalThis.Request) => Promise<Response> {
  return async (req) => {
    if (req.method !== 'POST') return reply({ error: 'use POST' }, 405)
    let call: Request
    try {
      call = await req.json()
    } catch {
      return reply({ error: 'the body is not JSON' }, 400)
    }
    if (!call || call.ui !== 1) return reply({ error: 'not a ui call' }, 400)
    const ctx: Context<S> = {
      page: call.page, action: call.action ?? null, values: call.values ?? {}, state: (call.state ?? null) as S | null,
      target: call.target ?? null, user: call.user ?? { name: '', kind: '' },
      get db() { return db() },
    }
    try {
      const out = await fn(ctx)
      const a: Answer = Array.isArray(out) ? { ui: 1, blocks: out } : out
      const bad = checkShape(a)
      if (bad) throw new Error(bad)
      return reply(a)
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e)
      console.error(`ui ${call.page}/${call.action ?? '-'}: ${msg}`)
      return reply({ ui: 1, blocks: [alert(msg, 'danger', { title: 'The plugin failed' })], toast: toast(msg, 'danger') })
    }
  }
}

/** Serves a ui function with Deno.serve (see respond). */
export function handler<S = unknown>(fn: Handler<S>): Deno.HttpServer {
  return Deno.serve(respond(fn))
}
