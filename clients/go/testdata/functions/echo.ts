Deno.serve(async (req: Request) => {
  const body = await req.text()
  return new Response(JSON.stringify({
    method: req.method,
    body,
    contentType: req.headers.get('content-type'),
    hasAuth: !!req.headers.get('authorization'),
  }), { headers: { 'content-type': 'application/json' } })
})
