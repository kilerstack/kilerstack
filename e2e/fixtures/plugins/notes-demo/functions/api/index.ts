// The client API of the plugin: add a note, read the count and the settings.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 5 })

Deno.serve(async (req) => {
  if (req.method === 'POST') {
    const { body } = await req.json()
    const [row] = await sql`insert into plugin_notes_demo.notes (body) values (${body}) returning id`
    return Response.json({ id: Number(row.id) })
  }
  const [{ count }] = await sql`select count(*)::int as count from plugin_notes_demo.notes`
  return Response.json({
    count,
    greeting: Deno.env.get('PLUGIN_NOTES_DEMO_SETTING_GREETING') ?? null,
    max_notes: Deno.env.get('PLUGIN_NOTES_DEMO_SETTING_MAX_NOTES') ?? null,
    extra: Deno.env.get('PLUGIN_NOTES_DEMO_SETTING_EXTRA') ?? null,
    has_token: Boolean(Deno.env.get('PLUGIN_NOTES_DEMO_API_TOKEN')),
  })
})
