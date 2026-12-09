// Shows what the user worker receives: path, query, method, body and a few headers.
Deno.serve(async (req) => {
  const u = new URL(req.url)
  const gbHeaders = [...req.headers.keys()].filter((h) => h.startsWith('x-gb-'))
  return new Response(
    JSON.stringify({
      method: req.method,
      path: u.pathname,
      query: u.search,
      body: await req.text(),
      authorization: req.headers.get('authorization') ? 'present' : null,
      gb_headers: gbHeaders,
    }),
    { headers: { 'Content-Type': 'application/json' } },
  )
})
