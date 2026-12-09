// Names of the env variables the function sees (never values).
Deno.serve(() => Response.json({ keys: Object.keys(Deno.env.toObject()).sort() }))
