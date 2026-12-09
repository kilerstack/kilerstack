// The old Supabase starter: serve() from std/http, not Deno.serve().
import { serve } from 'https://deno.land/std@0.168.0/http/server.ts'

serve((req: Request) => new Response(JSON.stringify({ via: 'std serve', method: req.method }), {
  headers: { 'content-type': 'application/json' },
}))
