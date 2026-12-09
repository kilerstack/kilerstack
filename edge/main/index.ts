// kilerstack main worker for the shared edge-runtime container.
//
// The kilerstack gateway proxies a request of project <ref> for function <slug> to
//
//   /<ref>/<slug>/<rest>          (query string unchanged)
//
// and has already checked verify_jwt. This worker opens (or reuses) a user
// worker for /home/deno/functions/<ref>/<slug> and forwards the request to it
// with the path rewritten to /<slug>/<rest>, like Supabase does.
//
// Inputs (internal headers, removed before the user function sees the request)
//   x-gb-version   token that changes on every deploy or secret change; a new token forces a new user worker
//   x-gb-env       base64 of a JSON object: SUPABASE_* variables and the project secrets
//
// Limits come from the container env: GB_FN_MEMORY_MB, GB_FN_TIMEOUT_MS,
// GB_FN_CPU_SOFT_MS, GB_FN_CPU_HARD_MS.

const FUNCTIONS_DIR = Deno.env.get('GB_FUNCTIONS_DIR') ?? '/home/deno/functions'

function intEnv(name: string, def: number): number {
  const n = Number(Deno.env.get(name))
  return Number.isFinite(n) && n >= 0 && Deno.env.get(name) !== undefined && Deno.env.get(name) !== '' ? n : def
}

const MEMORY_MB = intEnv('GB_FN_MEMORY_MB', 256)
const TIMEOUT_MS = intEnv('GB_FN_TIMEOUT_MS', 150_000)
const CPU_SOFT_MS = intEnv('GB_FN_CPU_SOFT_MS', 0)
const CPU_HARD_MS = intEnv('GB_FN_CPU_HARD_MS', 0)

const REF_RE = /^[a-z][a-z0-9]{3,29}$/
const SLUG_RE = /^[A-Za-z][A-Za-z0-9_-]{0,62}$/

// ref/slug -> version token of the user worker that was created last.
const created = new Map<string, string>()

function json(status: number, body: Record<string, unknown>): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json' },
  })
}

async function exists(path: string): Promise<boolean> {
  try {
    await Deno.stat(path)
    return true
  } catch {
    return false
  }
}

// The import map of a function: its own deno.json or import_map.json first,
// then the one shared by the whole functions directory.
async function importMapFor(ref: string, slug: string): Promise<string | undefined> {
  const dirs = [`${FUNCTIONS_DIR}/${ref}/${slug}`, `${FUNCTIONS_DIR}/${ref}`]
  for (const dir of dirs) {
    for (const name of ['deno.json', 'deno.jsonc', 'import_map.json']) {
      if (await exists(`${dir}/${name}`)) return `${dir}/${name}`
    }
  }
  return undefined
}

function envFrom(req: Request): [string, string][] {
  const raw = req.headers.get('x-gb-env')
  if (!raw) return []
  try {
    const bytes = Uint8Array.from(atob(raw), (c) => c.charCodeAt(0))
    const obj = JSON.parse(new TextDecoder().decode(bytes))
    return Object.entries(obj).map(([k, v]) => [k, String(v)] as [string, string])
  } catch {
    return []
  }
}

// deno-lint-ignore no-explicit-any
const EdgeRuntime = (globalThis as any).EdgeRuntime

Deno.serve(async (req: Request) => {
  const url = new URL(req.url)
  if (url.pathname === '/_health') return new Response('ok')

  const [, ref = '', slug = '', ...rest] = url.pathname.split('/')
  if (!REF_RE.test(ref) || !SLUG_RE.test(slug)) {
    return json(400, { code: 'BAD_REQUEST', message: 'path must be /<ref>/<function>[/...]' })
  }
  // Defence in depth: the gateway names the function it checked verify_jwt for.
  // The path (already normalized by URL parsing) must still point at it, and
  // no dot segment may be left to climb out of /<ref>/<slug>.
  const checked = req.headers.get('x-gb-fn')
  if (checked !== `${ref}/${slug}` || rest.some((s) => s === '.' || s === '..')) {
    return json(400, { code: 'BAD_REQUEST', message: 'path does not match the checked function' })
  }
  const servicePath = `${FUNCTIONS_DIR}/${ref}/${slug}`
  // A deploy replaces the directory; allow a moment for the swap to finish.
  let found = await exists(servicePath)
  for (let i = 0; i < 4 && !found; i++) {
    await new Promise((r) => setTimeout(r, 50))
    found = await exists(servicePath)
  }
  if (!found) {
    return json(404, { code: 'NOT_FOUND', message: 'Requested function was not found' })
  }

  const key = `${ref}/${slug}`
  const version = req.headers.get('x-gb-version') ?? ''
  const forceCreate = created.get(key) !== version

  // The user function must not see kilerstack-internal headers.
  const headers = new Headers(req.headers)
  for (const h of [...headers.keys()]) if (h.startsWith('x-gb-')) headers.delete(h)
  // Never log or forward x-gb-env: it carries the secrets.

  const target = new URL(req.url)
  target.pathname = '/' + [slug, ...rest].join('/')

  try {
    const envVars = envFrom(req)
    if (forceCreate) console.log(`[kilerstack] open worker ${key} version=${version} env_keys=${envVars.length}`)
    // Right after a deploy the bind mount can show the old tree for a moment
    // (seen on Docker Desktop): retry while the entrypoint is "not found".
    let worker
    for (let attempt = 0; ; attempt++) {
      try {
        worker = await EdgeRuntime.userWorkers.create({
          servicePath,
          memoryLimitMb: MEMORY_MB,
          workerTimeoutMs: TIMEOUT_MS,
          cpuTimeSoftLimitMs: CPU_SOFT_MS || undefined,
          cpuTimeHardLimitMs: CPU_HARD_MS || undefined,
          noModuleCache: false,
          importMapPath: await importMapFor(ref, slug),
          envVars,
          forceCreate: forceCreate || attempt > 0,
          netAccessDisabled: false,
          customModuleRoot: '',
        })
        break
      } catch (e) {
        const msg = (e as { message?: string })?.message ?? ''
        if (attempt >= 10 || !/Module not found|No such file|NotFound|ENOENT/i.test(msg)) throw e
        await new Promise((r) => setTimeout(r, 150))
      }
    }
    created.set(key, version)
    const forwarded = new Request(target, {
      method: req.method,
      headers,
      body: req.body,
      // @ts-ignore duplex is required by Deno for a streamed body
      duplex: 'half',
    })
    EdgeRuntime.applySupabaseTag(req, forwarded)
    return await worker.fetch(forwarded)
  } catch (e) {
    created.delete(key)
    const name = (e as { name?: string })?.name ?? 'Error'
    const message = (e as { message?: string })?.message ?? String(e)
    // The worker hit its memory, CPU or wall clock limit (Supabase answers 546).
    if (name === 'WorkerRequestCancelled' || /memory limit|wall.?clock|time ?limit|cpu time/i.test(message)) {
      return json(546, { code: 'WORKER_LIMIT', message: 'Function exceeded a resource limit (memory, CPU or time)' })
    }
    console.error(`[kilerstack] ${key}: ${name}: ${message}`)
    return json(500, { code: 'WORKER_ERROR', message })
  }
})
