// UX audit round 2 (panel). Each test pins one defect found by the Playwright audit.
// They fail until the defect is fixed. Run: node --test panel-ux-audit2.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { startServer, createProject, deleteProject, psql } from './helpers/server.mjs'
import { panelSession } from './helpers/panel.mjs'

let srv, proj, p

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, 'uxa2')
  p = await panelSession(srv)
})

after(async () => {
  if (proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

// UA2-1: the grid/list switch on /projects must carry a real query string.
// The link currently holds the whole query as one escaped path: /projects?%2fprojects%3fview%3dlist
test('UA2-1 projects view switch links are well formed', async () => {
  const r = await p.html('/projects')
  const hrefs = [...r.text.matchAll(/href="(\/projects\?[^"]*view[^"]*)"/g)].map((m) => m[1])
  assert.ok(hrefs.length >= 2, 'expected grid and list links')
  for (const h of hrefs) assert.doesNotMatch(h, /%2f|%3f|%3d/i, `malformed link ${h}`)
  assert.ok(hrefs.some((h) => /view=list/.test(h)))
})

// UA2-2: the Download link of the log page must keep service and range.
// Today the query is escaped as one string (range%3d1h%26service%3dauth) and the server returns the db log.
test('UA2-2 log download keeps service and range', async () => {
  const r = await p.html(`/projects/${proj.ref}/logs?service=auth&range=15m`)
  const m = r.text.match(/href="([^"]*\/logs\/_download\?[^"]*)"/)
  assert.ok(m, 'download link missing')
  assert.match(m[1], /service=auth/)
  assert.match(m[1], /range=15m/)
  const d = await p.html(m[1].replace(/&amp;/g, '&'))
  assert.match(d.headers.get('content-disposition') || '', /-auth\.log/)
})

// UA2-3: an unknown path answers with a styled page (layout + stylesheet), not a bare text line.
test('UA2-3 404 page uses the panel layout', async () => {
  const r = await p.html(`/projects/${proj.ref}/nonexistent`)
  assert.equal(r.status, 404)
  assert.match(r.text, /<link[^>]+stylesheet/i, 'bare 404 text has no stylesheet')
})

// UA2-4: the Insert row sheet must let the user type into a nullable text column.
// The textarea starts disabled (mode NULL) and a click does not enable it.
test('UA2-4 insert row: nullable text field accepts typing', async () => {
  psql(proj.ref, 'create table public.ua2(id int primary key, note text)')
  const r = await p.sheet(`/projects/${proj.ref}/tables?new=row&table=ua2`)
  const ta = r.text.match(/<textarea[^>]*name="v1"[^>]*>/)
  assert.ok(ta, 'note textarea missing')
  assert.doesNotMatch(ta[0], /\sdisabled/, 'textarea is disabled until the mode select changes')
})
