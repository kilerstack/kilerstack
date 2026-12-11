// The env this function sees (test fixture: values included).
Deno.serve(() => Response.json({ env: Deno.env.toObject() }))
