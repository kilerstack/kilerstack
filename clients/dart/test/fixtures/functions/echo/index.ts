// Used by the integration tests: answers with what it got.
Deno.serve(async (req: Request) => {
  const text = await req.text();
  let body: unknown = null;
  try {
    body = text ? JSON.parse(text) : null;
  } catch {
    body = text;
  }
  const url = new URL(req.url);
  if (url.searchParams.get("fail") === "1") {
    return new Response(JSON.stringify({ error: "asked to fail" }), {
      status: 418,
      headers: { "content-type": "application/json" },
    });
  }
  return new Response(
    JSON.stringify({
      method: req.method,
      body,
      query: Object.fromEntries(url.searchParams),
      hasAuth: (req.headers.get("authorization") ?? "").startsWith("Bearer "),
      custom: req.headers.get("x-custom"),
    }),
    { headers: { "content-type": "application/json" } },
  );
});
