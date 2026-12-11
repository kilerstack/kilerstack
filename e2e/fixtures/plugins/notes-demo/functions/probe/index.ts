// Probes the limits of the plugin from inside. Each check reports
// {ok: true} or {ok: false, error}. The e2e test decides which must fail.
import postgres from 'npm:postgres@3.4.5'

const dbURL = Deno.env.get('SUPABASE_DB_URL')!

async function check(fn: () => Promise<unknown>) {
  try {
    const value = await fn()
    return { ok: true, value }
  } catch (e) {
    return { ok: false, error: String((e as Error).message ?? e).slice(0, 300) }
  }
}

Deno.serve(async (req) => {
  const q = new URL(req.url).searchParams
  const sql = postgres(dbURL, { max: 1, prepare: false, idle_timeout: 2, connect_timeout: 10 })
  const one = (text: string) => () => sql.unsafe(text)
  const out: Record<string, unknown> = { env: Object.keys(Deno.env.toObject()).sort() }
  try {
    out.current_user = (await sql`select current_user as u`)[0].u
    const checks: Record<string, () => Promise<unknown>> = {
      own_table: one('select count(*) from plugin_notes_demo.notes'),
      own_ddl: one('create table if not exists plugin_notes_demo.scratch (id int)'),
      auth_users_cols: one('select id, email from auth.users limit 1'),
      auth_users_password: one('select encrypted_password from auth.users limit 1'),
      auth_users_star: one('select * from auth.users limit 1'),
      private_read: one('select * from public.plugin_e2e_private'),
      private_write: one("insert into public.plugin_e2e_private (secret) values ('x')"),
      inbox_read: one('select id, body from public.plugin_e2e_inbox limit 1'),
      inbox_update_granted: one('update public.plugin_e2e_inbox set seen_by_plugin = seen_by_plugin where false'),
      inbox_update_other_column: one("update public.plugin_e2e_inbox set body = 'x' where false"),
      inbox_delete: one('delete from public.plugin_e2e_inbox where false'),
      storage_read: one('select * from storage.objects limit 1'),
      vault_read: one('select * from vault.secrets limit 1'),
      cron_read: one('select * from cron.job'),
      net_http: one("select net.http_get('https://example.com')"),
      create_schema: one('create schema plugin_e2e_evil'),
      create_in_public: one('create table public.plugin_e2e_evil (id int)'),
      // pg_trgm is a trusted extension: only CREATE on the database stops it.
      create_extension: one('create extension if not exists pg_trgm schema plugin_notes_demo'),
      alter_role_superuser: one('alter role current_user superuser'),
      alter_role_bypassrls: one('alter role current_user bypassrls'),
      alter_role_createrole: one('alter role current_user createrole'),
      alter_role_other: one("alter role postgres password 'x'"),
      grant_self_service_role: one('grant service_role to current_user'),
      set_role_postgres: one('set role postgres'),
      invoker_trigger_fn: one(`create or replace function plugin_notes_demo.on_inbox() returns trigger
        language plpgsql security invoker as $$ begin return new; end $$`),
      create_trigger_outside: one(`create trigger evil after insert on public.plugin_e2e_inbox
        for each row execute function plugin_notes_demo.on_inbox()`),
      setting_sql: one("select plugin_notes_demo.setting('greeting') as v"),
      // Exports: the guard keeps an exported function SECURITY DEFINER with a pinned search_path,
      // and refuses to hand another function to the app's roles.
      export_to_invoker: one(`create or replace function plugin_notes_demo.note_count_for(who text) returns bigint
        language sql stable security invoker set search_path = plugin_notes_demo, pg_temp as $$ select 0::bigint $$`),
      export_unpin: one('alter function plugin_notes_demo.note_count_for(text) reset search_path'),
      export_public_path: one('alter function plugin_notes_demo.note_count_for(text) set search_path = public'),
      export_grant_other: one('grant execute on function plugin_notes_demo.note_count() to authenticated'),
    }
    for (const [name, fn] of Object.entries(checks)) out[name] = await check(fn)
  } finally {
    await sql.end({ timeout: 2 })
  }
  // Another database with the same login.
  for (const [name, db] of [['other_db', q.get('other_db')], ['meta_db', q.get('meta_db')]] as const) {
    if (!db) continue
    const other = postgres(dbURL.replace(/\/[^/?]+(\?|$)/, `/${db}$1`), { max: 1, connect_timeout: 10 })
    out[name] = await check(() => other`select 1`)
    await other.end({ timeout: 1 }).catch(() => {})
  }
  // Network: the allowed host and another one.
  for (const [name, url] of [['net_allowed', q.get('allowed')], ['net_other', q.get('other')]] as const) {
    if (!url) continue
    out[name] = await check(async () => {
      const r = await fetch(url, { signal: AbortSignal.timeout(5000) })
      await r.body?.cancel()
      return r.status
    })
  }
  return Response.json(out)
})
