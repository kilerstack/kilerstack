// Deployed with verify_jwt=false (webhook style): callable without any key.
Deno.serve(() => new Response(JSON.stringify({ open: true }), { headers: { 'Content-Type': 'application/json' } }))
