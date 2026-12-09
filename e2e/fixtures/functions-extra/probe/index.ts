// Echoes what reaches the function: method, URL parts, selected headers, body (text and SHA-256).
Deno.serve(async (req) => {
  const u = new URL(req.url)
  const buf = new Uint8Array(await req.arrayBuffer())
  const digest = await crypto.subtle.digest('SHA-256', buf)
  const sha = [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, '0')).join('')
  const h = (n: string) => req.headers.get(n)
  return Response.json({
    method: req.method,
    pathname: u.pathname,
    search: u.search,
    params: Object.fromEntries(u.searchParams),
    contentType: h('content-type'),
    custom: h('x-custom'),
    hasAuth: !!h('authorization'),
    hasApikey: !!h('apikey'),
    gb: [...req.headers.keys()].filter((k) => k.startsWith('x-gb-')),
    length: buf.length,
    sha256: sha,
    text: buf.length < 2000 ? new TextDecoder().decode(buf) : null,
  })
})
