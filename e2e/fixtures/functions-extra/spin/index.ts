// Burns CPU in a loop that never yields: only a CPU or wall clock limit stops it.
Deno.serve(() => {
  while (true) { /* spin */ }
})
