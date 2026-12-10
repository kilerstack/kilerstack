import { AuthClient, MemoryStorage, defaultStorage } from './auth.js'
import { FunctionsClient } from './functions.js'
import { type FetchLike, normalizeUrl } from './http.js'
import { PostgrestClient } from './postgrest.js'
import { RealtimeClient, type ChannelConfig, type RealtimeChannel } from './realtime.js'
import { StorageClient } from './storage.js'
import type { ClientOptions } from './types.js'
import { VERSION } from './version.js'

/** One client for one project. It holds the session and passes it to every service. */
export class KilerstackClient {
  readonly auth: AuthClient
  readonly storage: StorageClient
  readonly functions: FunctionsClient
  readonly realtime: RealtimeClient
  private readonly rest: PostgrestClient

  constructor(url: string, key: string, options: ClientOptions = {}) {
    if (!key) throw new Error('kilerstack: the project key is required')
    const base = normalizeUrl(url)
    const f = options.fetch ?? (typeof globalThis.fetch === 'function' ? globalThis.fetch.bind(globalThis) : undefined)
    if (!f) throw new Error('kilerstack: no fetch in this runtime. Pass `fetch` in the options.')
    const fetchFn: FetchLike = f
    const headers = { 'X-Client-Info': `kilerstack-ts/${VERSION}`, ...options.headers }
    const persist = options.auth?.persistSession ?? true

    this.auth = new AuthClient({
      url: base,
      key,
      fetch: fetchFn,
      headers,
      autoRefreshToken: options.auth?.autoRefreshToken ?? true,
      persistSession: persist,
      storage: options.auth?.storage ?? (persist ? defaultStorage() : new MemoryStorage()),
      storageKey: options.auth?.storageKey ?? 'kilerstack.auth.token',
      timeoutMs: options.timeoutMs,
    })
    const accessToken = () => this.auth.accessToken()
    this.rest = new PostgrestClient({ url: base, key, fetch: fetchFn, headers, schema: options.db?.schema ?? 'public', accessToken, timeoutMs: options.timeoutMs })
    this.storage = new StorageClient({ url: base, key, fetch: fetchFn, headers, accessToken, timeoutMs: options.timeoutMs })
    this.functions = new FunctionsClient({ url: base, key, fetch: fetchFn, headers, accessToken, timeoutMs: options.timeoutMs })
    this.realtime = new RealtimeClient({ url: base, key, fetch: fetchFn, headers, accessToken, options: options.realtime ?? {}, timeoutMs: options.timeoutMs })

    // Keep the socket token in step with the session.
    this.auth.onAuthStateChange((event, session) => {
      if (event === 'SIGNED_IN' || event === 'TOKEN_REFRESHED' || event === 'INITIAL_SESSION') {
        if (session) void this.realtime.setAuth(session.access_token)
      } else if (event === 'SIGNED_OUT') void this.realtime.setAuth(undefined)
    })
  }

  /** Start a query on a table. */
  from: PostgrestClient['from'] = (table) => this.rest.from(table)
  /** Call a database function. */
  rpc: PostgrestClient['rpc'] = (fn, args, o) => this.rest.rpc(fn, args, o)
  /** Use another database schema for REST calls. */
  schema: PostgrestClient['schema'] = (name) => this.rest.schema(name)

  channel(name: string, config?: ChannelConfig): RealtimeChannel {
    return this.realtime.channel(name, config)
  }
  getChannels(): RealtimeChannel[] {
    return this.realtime.getChannels()
  }
  removeChannel(ch: RealtimeChannel) {
    return this.realtime.removeChannel(ch)
  }
  removeAllChannels() {
    return this.realtime.removeAllChannels()
  }

  /** Stop timers and close the socket. Call it when you are done with the client. */
  async close(): Promise<void> {
    this.auth.stopAutoRefresh()
    await this.realtime.removeAllChannels()
  }
}

/**
 * Create a client.
 *
 * @param url the project URL: `https://<ref>.<base domain>` or `http://<server>/p/<ref>`
 * @param key the anon key (apps) or the service_role key (servers only)
 */
export function createClient(url: string, key: string, options?: ClientOptions): KilerstackClient {
  return new KilerstackClient(url, key, options)
}
