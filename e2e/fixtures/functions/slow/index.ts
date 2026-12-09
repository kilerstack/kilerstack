// Waits longer than the wall clock limit the e2e test sets (KILERSTACK_FN_TIMEOUT_MS).
Deno.serve(async () => {
  await new Promise((resolve) => setTimeout(resolve, 60_000))
  return new Response('too late')
})
