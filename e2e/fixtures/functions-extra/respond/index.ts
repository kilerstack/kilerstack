// The response is chosen by the query: status, size (bytes), redirect, cookies, header.
Deno.serve((req) => {
  const q = new URL(req.url).searchParams
  const status = Number(q.get('status') ?? 200)
  const headers = new Headers({ 'x-fn-header': 'yes', 'access-control-allow-origin': 'https://not-the-gateway.example' })
  if (q.get('cookies')) {
    headers.append('set-cookie', 'a=1; Path=/')
    headers.append('set-cookie', 'b=2; Path=/')
  }
  if (q.get('location')) headers.set('location', q.get('location')!)
  if (status === 204 || status === 304) return new Response(null, { status, headers })
  const size = Number(q.get('size') ?? 0)
  if (size > 0) {
    headers.set('content-type', 'application/octet-stream')
    const b = new Uint8Array(size)
    for (let i = 0; i < size; i++) b[i] = i % 251
    return new Response(b, { status, headers })
  }
  headers.set('content-type', 'application/json')
  return new Response(JSON.stringify({ ok: true, status }), { status, headers })
})
