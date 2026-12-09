import { json } from '../_shared/cors.ts'

Deno.serve(() =>
  json({
    value: Deno.env.get('E2E_SECRET') ?? null,
    has_url: !!Deno.env.get('SUPABASE_URL'),
    has_anon: !!Deno.env.get('SUPABASE_ANON_KEY'),
    has_service: !!Deno.env.get('SUPABASE_SERVICE_ROLE_KEY'),
    has_db_url: !!Deno.env.get('SUPABASE_DB_URL'),
  })
)
