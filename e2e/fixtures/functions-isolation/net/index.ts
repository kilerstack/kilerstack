// fetch(?url=...) and report the outcome: {status} or {error: <error name>}.
// ?self=1 fetches the project's own REST API through SUPABASE_URL.
Deno.serve(async (req) => {
  const q = new URL(req.url).searchParams
  let target = q.get('url') ?? ''
  const headers: Record<string, string> = {}
  if (q.get('self')) {
    target = `${Deno.env.get('SUPABASE_URL')}/rest/v1/`
    headers.apikey = Deno.env.get('SUPABASE_ANON_KEY') ?? ''
  }
  try {
    const r = await fetch(target, { headers, signal: AbortSignal.timeout(5000) })
    await r.body?.cancel()
    return Response.json({ status: r.status })
  } catch (e) {
    return Response.json({ error: (e as Error).name, message: String((e as Error).message).slice(0, 300) })
  }
})
