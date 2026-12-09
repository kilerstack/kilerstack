// Writes marker lines to stdout and stderr.
Deno.serve((req) => {
  const m = new URL(req.url).searchParams.get('m') ?? 'none'
  console.log(`e2e-log-line stdout ${m}`)
  console.error(`e2e-log-line stderr ${m}`)
  return new Response('logged')
})
