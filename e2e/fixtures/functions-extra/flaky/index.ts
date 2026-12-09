// ?die=1 ends the whole process. Any other call returns a counter that lives in the process.
let counter = 0
Deno.serve((req) => {
  if (new URL(req.url).searchParams.get('die')) Deno.exit(1)
  counter++
  return Response.json({ counter })
})
