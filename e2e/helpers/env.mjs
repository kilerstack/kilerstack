// Settings shared by all e2e helpers. They follow the same KILERSTACK_* env
// names as the server, so one `export` serves the server and the tests.
import path from 'node:path'
import { fileURLToPath } from 'node:url'

export const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..')
export const INSTANCE = process.env.KILERSTACK_INSTANCE || 'dev'
export const PORT_RANGE = process.env.KILERSTACK_PORT_RANGE || '8000-8999'
export const FIRST_PORT = Number(PORT_RANGE.split('-')[0])
export const LISTEN = process.env.KILERSTACK_LISTEN || `127.0.0.1:${FIRST_PORT}`
export const HOST = LISTEN.split(':')[0] === '0.0.0.0' ? '127.0.0.1' : LISTEN.split(':')[0]
export const PORT = Number(LISTEN.split(':')[1])
export const ORIGIN = `http://${HOST}:${PORT}`
export const DATA_DIR = process.env.KILERSTACK_DATA_DIR || path.join(ROOT, 'data', INSTANCE)
export const BIN = path.join(ROOT, 'bin', 'kilerstack')
// Host mode is tested with this domain and a Host header. No DNS needed.
export const BASE_DOMAIN = 'gb.test'
// KILERSTACK_LEGACY_NAMES=growbase runs the server with the old names (gb-<instance>-*, DB "growbase").
export const LEGACY = process.env.KILERSTACK_LEGACY_NAMES === 'growbase'
export const PREFIX = LEGACY ? 'gb' : 'ks'
export const META_DB = LEGACY ? 'growbase' : 'kilerstack'
export const DB_CONTAINER = `${PREFIX}-${INSTANCE}-db`
