// Answers at once and never reads the request body, like an auth check that fails.
Deno.serve(() => new Response('unauthorized', { status: 401 }))
