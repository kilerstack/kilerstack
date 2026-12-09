// Answers at once and logs a marker 400 ms later, through EdgeRuntime.waitUntil.
// deno-lint-ignore no-explicit-any
const rt = (globalThis as any).EdgeRuntime
Deno.serve((req) => {
  const m = new URL(req.url).searchParams.get('m') ?? 'none'
  rt.waitUntil((async () => {
    await new Promise((r) => setTimeout(r, 400))
    console.log(`e2e-bg-line ${m}`)
  })())
  return new Response('accepted', { status: 202 })
})
