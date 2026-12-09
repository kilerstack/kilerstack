import { corsHeaders, json } from '../_shared/cors.ts'

Deno.serve(async (req) => {
  if (req.method === 'OPTIONS') return new Response('ok', { headers: corsHeaders })
  let name = 'world'
  try {
    const body = await req.json()
    if (body?.name) name = String(body.name)
  } catch { /* no body */ }
  return json({ message: `hello ${name}`, version: 1 })
})
