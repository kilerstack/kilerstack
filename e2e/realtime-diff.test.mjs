// Differential test: the same realtime-js scenarios against the Realtime
// container (Elixir) and against the built-in Go server, compared event by event.
//
// The test starts the server itself, twice, on your instance: first with
// KILERSTACK_REALTIME=container, then with KILERSTACK_REALTIME=builtin. Both runs use the same
// project and database, so only the Realtime implementation differs. It needs
// the server port free (stop `kilerstack serve` first); otherwise it is skipped.
//
// Each scenario returns what the clients received. Ids, times and refs are
// normalised; everything else must be equal. A scenario that cannot work on
// the container (a known gap of the Elixir server) says so in KNOWN_GAPS.
import fs from 'node:fs'
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject, psql } from './helpers/server.mjs'
import { ORIGIN } from './helpers/env.mjs'
import { realtimeScenarios } from './helpers/rt-scenarios.mjs'

const stamp = Date.now()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

async function portFree() {
  try { await fetch(`${ORIGIN}/healthz`, { signal: AbortSignal.timeout(1500) }); return false } catch { return true }
}

const results = {}
let proj
let skipAll = false

before(async () => { skipAll = !(await portFree()) })

// RT_DIFF_REUSE=container reuses the saved result of the container run (faster while you work on the
// built-in server). The file is local; delete it to run the container again.
const cacheFile = (mode) => new URL(`./rt-diff-${mode}.json.local`, import.meta.url)

async function phase(mode) {
  if (process.env.RT_DIFF_REUSE === mode && fs.existsSync(cacheFile(mode))) {
    results[mode] = JSON.parse(fs.readFileSync(cacheFile(mode), 'utf8'))
    const srv = await startServer({ mustSpawn: true, env: { KILERSTACK_REALTIME: mode } })
    try { if (!proj) proj = await createProject(srv, `e2e-rt-diff-${stamp}`) } finally { await srv.stop() }
    return
  }
  const srv = await startServer({ mustSpawn: true, env: { KILERSTACK_REALTIME: mode } })
  try {
    if (!proj) proj = await createProject(srv, `e2e-rt-diff-${stamp}`)
    const st = await srv.admin.request('GET', '/realtime')
    assert.equal(st.json.mode, mode, `server runs in ${mode} mode`)
    results[mode] = await realtimeScenarios({ srv, proj, mode, stamp, createClient, psql, sleep, first: !fs.existsSync(cacheFile('container')) && mode === 'container' || process.env.RT_DIFF_REUSE === 'container' && mode === 'builtin' })
    if (process.env.RT_DIFF_SAVE) fs.writeFileSync(cacheFile(mode), JSON.stringify(results[mode]))
  } finally {
    await srv.stop()
  }
}

test('differential: container mode', { timeout: 900000 }, async (t) => {
  if (skipAll) return t.skip(`a server already answers on ${ORIGIN}`)
  await phase('container')
})

test('differential: builtin mode', { timeout: 900000 }, async (t) => {
  if (skipAll) return t.skip(`a server already answers on ${ORIGIN}`)
  await phase('builtin')
})

test('differential: events equal in both modes', async (t) => {
  if (skipAll) return t.skip(`a server already answers on ${ORIGIN}`)
  assert.ok(results.container && results.builtin, 'both runs finished')
  const names = Object.keys(results.container)
  assert.ok(names.length >= 10, `scenarios: ${names.join(', ')}`)
  const bad = []
  for (const name of names) {
    const a = JSON.stringify(results.container[name], null, 1)
    const b = JSON.stringify(results.builtin[name], null, 1)
    if (a !== b) bad.push(`--- ${name}\ncontainer: ${a}\nbuiltin:   ${b}`)
  }
  assert.equal(bad.length, 0, `\n${bad.join('\n')}`)
})

after(async () => {
  // realtime-js keeps timers after a run; do not let them hold the process open.
  setTimeout(() => process.exit(process.exitCode ?? 0), 5000).unref()
  // The last phase left no server behind; the project needs one to be deleted.
  if (!proj || skipAll) return
  const srv = await startServer({ mustSpawn: true }).catch(() => null)
  if (srv) {
    await deleteProject(srv, proj.ref).catch(() => {})
    await srv.stop()
  }
})
