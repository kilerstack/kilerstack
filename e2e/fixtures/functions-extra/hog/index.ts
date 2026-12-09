// Allocates memory until the worker limit (KILERSTACK_FN_MEMORY_MB) stops it.
Deno.serve(() => {
  const chunks: Uint8Array[] = []
  for (let i = 0; i < 4000; i++) {
    const c = new Uint8Array(4 * 1024 * 1024)
    c.fill(i % 255) // touch the pages
    chunks.push(c)
  }
  return new Response(`allocated ${chunks.length * 4} MB`)
})
