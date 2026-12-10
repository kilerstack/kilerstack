Deno.serve(async (req) => {
  const body = await req.text()
  return new Response(
    JSON.stringify({
      method: req.method,
      body,
      contentType: req.headers.get('content-type'),
      hasAuth: req.headers.has('authorization'),
    }),
    { headers: { 'content-type': 'application/json' } },
  )
})
