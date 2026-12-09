// Same shape as the shared CORS helper that Supabase projects keep in supabase/functions/_shared.
export const corsHeaders = {
  'Access-Control-Allow-Origin': 'https://function-set-this.example',
  'Access-Control-Allow-Headers': 'authorization, x-client-info, apikey, content-type',
}

export function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { ...corsHeaders, 'Content-Type': 'application/json' },
  })
}
