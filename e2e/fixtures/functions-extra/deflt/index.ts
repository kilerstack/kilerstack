// `export default { fetch }` (no Deno.serve call).
export default {
  fetch(req: Request) {
    return Response.json({ via: 'default export', method: req.method })
  },
}
