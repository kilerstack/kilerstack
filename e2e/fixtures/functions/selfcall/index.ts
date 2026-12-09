// Calls its own project through SUPABASE_URL with supabase-js, like sayitup's delete-account:
// the caller's JWT identifies the user, the service role key reads data.
import { createClient } from '@supabase/supabase-js'
import { json } from '../_shared/cors.ts'

Deno.serve(async (req) => {
  const url = Deno.env.get('SUPABASE_URL')!
  const authHeader = req.headers.get('Authorization') ?? ''
  const asUser = createClient(url, Deno.env.get('SUPABASE_ANON_KEY')!, {
    global: { headers: { Authorization: authHeader } },
    auth: { persistSession: false },
  })
  const admin = createClient(url, Deno.env.get('SUPABASE_SERVICE_ROLE_KEY')!, {
    auth: { persistSession: false },
  })
  const { data: userData, error: userError } = await asUser.auth.getUser()
  const { data: rows, error: rowsError } = await admin.from('fn_items').select('id, label').order('id')
  return json({
    user_email: userData?.user?.email ?? null,
    user_error: userError?.message ?? null,
    rows,
    rows_error: rowsError?.message ?? null,
  })
})
