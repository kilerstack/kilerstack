// Server-sent events: three events, 300 ms apart. The test checks that the first one arrives early.
Deno.serve(() => {
  const enc = new TextEncoder()
  const body = new ReadableStream({
    async start(c) {
      for (let i = 0; i < 3; i++) {
        c.enqueue(enc.encode(`data: event${i}\n\n`))
        await new Promise((r) => setTimeout(r, 300))
      }
      c.close()
    },
  })
  return new Response(body, { headers: { 'content-type': 'text/event-stream', 'cache-control': 'no-cache' } })
})
