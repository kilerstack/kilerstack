Deno.serve(() => {
  throw new Error('boom from function')
})
