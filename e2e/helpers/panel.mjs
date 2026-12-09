// Panel session for e2e tests: log in with the admin password like a browser,
// then call pages (html) and htmx requests (hx) with the session and CSRF token.
//
//   const p = await panelSession(srv)
//   const r = await p.html('/projects')                       // GET, no htmx header
//   const r = await p.hx(path, 'POST', { name: 'x' })         // form post as htmx sends it
//   const r = await p.body(path, 'POST', buffer, 'text/plain') // raw body (uploads)
//   const r = await p.sheet(path)                             // what a sheet link loads (HX-Target: sheet-root)
//   const r = await p.json(path, 'POST', {a: 1})              // JSON request, parsed body in r.json
export async function panelSession(srv) {
  let cookie = ''
  let csrf = ''
  const html = async (path, init = {}) => {
    const r = await fetch(srv.origin + path, { redirect: 'manual', ...init, headers: { cookie, ...(init.headers || {}) } })
    const buf = Buffer.from(await r.arrayBuffer())
    return { status: r.status, text: buf.toString('utf8'), buf, headers: r.headers }
  }
  const g = await fetch(srv.origin + '/login')
  const lc = g.headers.getSetCookie().map((c) => c.split(';')[0]).join('; ')
  const tok = (await g.text()).match(/name="_login" value="([^"]+)"/)[1]
  const p = await fetch(srv.origin + '/login', {
    method: 'POST', redirect: 'manual',
    headers: { cookie: lc, origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({ _login: tok, password: srv.password, next: '/' }).toString(),
  })
  if (p.status !== 303) throw new Error(`panel login failed: ${p.status}`)
  cookie = p.headers.getSetCookie().map((c) => c.split(';')[0]).filter((c) => c.includes('session')).join('; ')
  csrf = (await html('/projects')).text.match(/name="csrf" content="([^"]+)"/)[1]

  const form = (data) => {
    // A value that is an array becomes repeated fields, like a browser form.
    const u = new URLSearchParams()
    for (const [k, v] of Object.entries(data || {})) {
      for (const x of Array.isArray(v) ? v : [v]) u.append(k, x)
    }
    return u.toString()
  }
  const hx = (path, method = 'GET', data, extra = {}) =>
    html(path, {
      method,
      headers: { 'hx-request': 'true', 'x-csrf-token': csrf, origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded', ...extra },
      body: data ? form(data) : undefined,
    })
  const body = (path, method, data, type = 'application/octet-stream', extra = {}) =>
    html(path, { method, headers: { 'x-csrf-token': csrf, origin: srv.origin, 'content-type': type, ...extra }, body: data })
  const sheet = (path) => hx(path, 'GET', undefined, { 'hx-target': 'sheet-root' })
  const region = (path, target) => hx(path, 'GET', undefined, { 'hx-target': target })
  const json = async (path, method = 'GET', data) => {
    const r = await html(path, {
      method,
      headers: { 'x-csrf-token': csrf, origin: srv.origin, 'content-type': 'application/json' },
      body: data === undefined ? undefined : JSON.stringify(data),
    })
    let j = null
    try { j = JSON.parse(r.text) } catch { /* not JSON */ }
    return { ...r, json: j }
  }
  // Same as hx, but a field may repeat: pass an array of [name, value] pairs.
  const hxPairs = (path, pairs) =>
    html(path, {
      method: 'POST',
      headers: { 'hx-request': 'true', 'x-csrf-token': csrf, origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded' },
      body: new URLSearchParams(pairs).toString(),
    })
  return { html, hx, hxPairs, body, sheet, region, json, get cookie() { return cookie }, get csrf() { return csrf }, origin: srv.origin }
}

/** Strip tags and collapse white space, so a test can look for visible text. */
export const text = (s) => s.replace(/<[^>]+>/g, ' ').replace(/&#(\d+);/g, (_, n) => String.fromCharCode(+n)).replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&amp;/g, '&').replace(/\s+/g, ' ')

/** Wait until fn() returns a truthy value. */
export async function until(fn, { timeout = 60000, every = 500, what = 'condition' } = {}) {
  const end = Date.now() + timeout
  for (;;) {
    const v = await fn()
    if (v) return v
    if (Date.now() > end) throw new Error('timeout waiting for ' + what)
    await new Promise((r) => setTimeout(r, every))
  }
}
