// Helpers for the e2e files of the catalog plugins (plugin-<id>.test.mjs):
// an admin token, the plugin admin API, users signed up through the
// project's auth, function calls with their JWTs, and SQL as a given role.
//
//   const ctx = await pluginContext(srv, proj)     // makes an admin token
//   await ctx.installCatalog('app-config')         // from the embedded catalog
//   const u = await ctx.signUp()                   // { id, jwt, email }
//   const r = await ctx.fn('app-config-get', { jwt: u.jwt, query: '?platform=ios' })
//   const a = await ctx.ui('app-config', 'flags', { action: 'add_flag', values: { name: 'x' } })   // a ui function page
//   const t = findBlock(a.blocks, (b) => b.type === 'table')
//   await ctx.close()
import assert from 'node:assert/strict'
import fs from 'node:fs'
import http from 'node:http'
import path from 'node:path'
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { DB_CONTAINER, INSTANCE, PREFIX } from './env.mjs'

export const PLUGINS_DIR = path.join(path.dirname(fileURLToPath(import.meta.url)), '..', '..', 'plugins')
export const BUILTIN = process.env.KILERSTACK_FUNCTIONS === 'builtin'

export const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

// sqlAs runs SQL in a project database, as supabase_admin or (role) as another role. Quiet output, one value per line.
export function sqlAs(ref, sql, role) {
  const input = (role ? `set role ${role};\n` : '') + sql + ';\n'
  return execFileSync('docker', ['exec', '-i', DB_CONTAINER, 'psql', '-U', 'supabase_admin', '-d', `p_${ref}`, '-v', 'ON_ERROR_STOP=1', '-qAt'],
    { input, encoding: 'utf8', stdio: ['pipe', 'pipe', 'pipe'] }).trim()
}

export const pluginLogin = (ref, id) => `p_${ref}_pl_${id.replaceAll('-', '_')}`

export const tarOf = (dir) => execFileSync('tar', ['-czf', '-', '-C', dir, '.'], { maxBuffer: 16 << 20 })

// copyPlugin copies plugins/<id> to a temp dir and lets edit change the manifest text.
export function copyPlugin(work, id, edit) {
  const dir = fs.mkdtempSync(path.join(work, `${id}-`))
  fs.cpSync(path.join(PLUGINS_DIR, id), dir, { recursive: true })
  const mf = path.join(dir, 'kilerstack-plugin.yaml')
  if (edit) fs.writeFileSync(mf, edit(fs.readFileSync(mf, 'utf8')))
  return dir
}

// hostForContainers is the host name a function container uses to reach a listener on this machine.
export function hostForContainers() {
  if (process.platform === 'darwin') return 'host.docker.internal'
  return execFileSync('docker', ['network', 'inspect', `${PREFIX}-${INSTANCE}-net`, '-f', '{{(index .IPAM.Config 0).Gateway}}'],
    { encoding: 'utf8' }).trim()
}

// mockServer starts an HTTP listener on all interfaces. handler(req, body) returns {status, json} or {status, text}.
// It records every request in .requests.
export async function mockServer(handler) {
  const requests = []
  const server = http.createServer(async (req, res) => {
    const chunks = []
    for await (const c of req) chunks.push(c)
    const body = Buffer.concat(chunks).toString('utf8')
    const rec = { method: req.method, url: req.url, headers: req.headers, body }
    requests.push(rec)
    try {
      const out = await handler(rec)
      res.writeHead(out.status ?? 200, { 'content-type': out.json !== undefined ? 'application/json' : 'text/plain' })
      res.end(out.json !== undefined ? JSON.stringify(out.json) : (out.text ?? ''))
    } catch (e) {
      res.writeHead(500, { 'content-type': 'text/plain' })
      res.end(String(e))
    }
  })
  await new Promise((r) => server.listen(0, '0.0.0.0', r))
  const host = `${hostForContainers()}:${server.address().port}`
  return { server, requests, host, url: `http://${host}`, close: () => new Promise((r) => server.close(r)) }
}

// findBlock walks a block tree (children in blocks, actions, tabs[].blocks) and returns the first match.
export function findBlock(blocks, pred) {
  for (const b of blocks ?? []) {
    if (pred(b)) return b
    const kids = [...(b.blocks ?? []), ...(b.actions ?? []), ...(b.tabs ?? []).flatMap((t) => t.blocks ?? [])]
    const hit = findBlock(kids, pred)
    if (hit) return hit
  }
  return null
}

// allBlocks lists every block of a tree.
export function allBlocks(blocks) {
  const out = []
  findBlock(blocks, (b) => { out.push(b); return false })
  return out
}

export async function pluginContext(srv, proj) {
  const name = `e2e-plugin-${proj.ref}-${Date.now()}`
  const t = await srv.admin.request('POST', '/tokens', { name })
  assert.equal(t.status, 201, t.text)
  const token = t.json.token
  let n = 0

  async function api(method, p, body, { gzip } = {}) {
    const headers = { authorization: `Bearer ${token}` }
    if (gzip) headers['content-type'] = 'application/gzip'
    else if (body !== undefined) headers['content-type'] = 'application/json'
    const r = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/plugins${p}`, {
      method, headers, body: gzip ?? (body === undefined ? undefined : JSON.stringify(body)),
    })
    const text = await r.text()
    let json = null
    try { json = JSON.parse(text) } catch {}
    return { status: r.status, text, json }
  }

  async function fn(slug, { jwt, apikey, method, body, query = '', headers = {} } = {}) {
    const h = { apikey: apikey ?? proj.anonKey, ...headers }
    if (jwt) h.authorization = `Bearer ${jwt}`
    let payload
    if (body !== undefined) {
      payload = typeof body === 'string' ? body : JSON.stringify(body)
      h['content-type'] ??= 'application/json'
    }
    const r = await fetch(`${proj.url}/functions/v1/${slug}${query}`, { method: method ?? (body === undefined ? 'GET' : 'POST'), headers: h, body: payload })
    const text = await r.text()
    let json = null
    try { json = JSON.parse(text) } catch {}
    return { status: r.status, text, json, headers: r.headers }
  }

  return {
    token,
    api,
    fn,
    async installCatalog(id, query = '') {
      const r = await api('POST', `/install-from-catalog${query}`, { id })
      assert.ok(r.status === 201 || r.status === 200, r.text)
      return r.json
    },
    async installDir(dir, query = '') {
      const r = await api('POST', query, undefined, { gzip: tarOf(dir) })
      assert.ok(r.status === 201 || r.status === 200, r.text)
      return r.json
    },
    async uninstall(id) {
      const r = await api('DELETE', `/${id}`)
      assert.equal(r.status, 200, r.text)
      return r.json
    },
    async settings(id, values) {
      const r = await api('PUT', `/${id}/settings`, values)
      assert.equal(r.status, 200, r.text)
      return r.json
    },
    async secrets(id, set) {
      const r = await api('PUT', `/${id}/secrets`, { set })
      assert.equal(r.status, 200, r.text)
      return r.json
    },
    async health(id) {
      const r = await api('POST', `/${id}/health`)
      assert.equal(r.status, 200, r.text)
      return r.json
    },
    // ui calls the page of a ui function; state is the token the last answer gave. Returns the parsed answer.
    // It waits when the rate limit of the route (8 calls per second per plugin) answers 429.
    async ui(id, page, body = {}, { status = 200 } = {}) {
      let r
      for (let i = 0; i < 30; i++) {
        r = await api('POST', `/${id}/ui/${page}`, body)
        if (r.status !== 429 || status === 429) break
        await sleep(250)
      }
      assert.equal(r.status, status, r.text)
      return r.json
    },
    async page(id, page) {
      const r = await api('POST', `/${id}/pages/${page}`, {})
      assert.equal(r.status, 200, r.text)
      return r.json
    },
    // signUp makes a confirmed user through the project's auth and returns its id and access token.
    // Each call comes from another documentation address (X-Forwarded-For), so the per-IP signup limit does not stop a long test.
    async signUp() {
      const i = n++
      const email = `pl-${proj.ref}-${Date.now()}-${i}@example.com`
      const from = `198.51.${100 + Math.floor(i / 250) % 10}.${(i % 250) + 1}`
      const r = await fetch(`${proj.url}/auth/v1/signup`, {
        method: 'POST', headers: { apikey: proj.anonKey, 'content-type': 'application/json', 'x-forwarded-for': from },
        body: JSON.stringify({ email, password: 'pl-e2e-password-1' }),
      })
      const j = await r.json()
      assert.equal(r.status, 200, JSON.stringify(j))
      assert.ok(j.access_token, 'autoconfirm gives a session')
      return { id: j.user.id, jwt: j.access_token, email }
    },
    async close() {
      const list = await srv.admin.request('GET', '/tokens').catch(() => null)
      for (const tk of list?.json?.tokens ?? []) if (tk.name === name) await srv.admin.request('DELETE', `/tokens/${tk.id}`)
    },
  }
}
