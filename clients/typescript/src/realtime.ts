import { messageOf } from './errors.js'
import { type FetchLike, joinUrl, makeSignal } from './http.js'
import type { RealtimeOptions, WebSocketLike } from './types.js'

export interface RealtimeInit {
  /** Project URL. The socket lives at `<url>/realtime/v1/websocket`. */
  url: string
  key: string
  fetch: FetchLike
  headers: Record<string, string>
  accessToken: () => Promise<string | undefined>
  options: RealtimeOptions
  timeoutMs?: number
}

export type SubscribeStatus = 'SUBSCRIBED' | 'TIMED_OUT' | 'CHANNEL_ERROR' | 'CLOSED'
export type PushStatus = 'ok' | 'error' | 'timed out'

export interface ChannelConfig {
  broadcast?: {
    /** Receive your own messages. Default false. */
    self?: boolean
    /** Wait for the server to confirm each `send`. Default false. */
    ack?: boolean
  }
  presence?: {
    /** Your key in the presence state. Default: a random id from the server. */
    key?: string
  }
  /** A private channel checks the policies on `realtime.messages`. */
  private?: boolean
}

export interface PresenceMeta {
  presence_ref: string
  [key: string]: unknown
}
export type PresenceState = Record<string, PresenceMeta[]>

export interface PostgresChangePayload<T = Record<string, any>> {
  schema: string
  table: string
  commit_timestamp: string
  eventType: 'INSERT' | 'UPDATE' | 'DELETE'
  new: T | Record<string, never>
  old: Partial<T> | Record<string, never>
  errors: string[] | null
}

export interface PostgresChangesFilter {
  event: 'INSERT' | 'UPDATE' | 'DELETE' | '*'
  schema: string
  table?: string
  /** For example `id=eq.5`. */
  filter?: string
}

type Binding =
  | { type: 'broadcast'; event: string; cb: (p: { type: 'broadcast'; event: string; payload: any }) => void }
  | { type: 'presence'; event: 'sync' | 'join' | 'leave'; cb: (p: any) => void }
  | { type: 'postgres_changes'; filter: PostgresChangesFilter; id?: number; cb: (p: PostgresChangePayload) => void }
  | { type: 'system'; cb: (p: any) => void }

interface Frame {
  topic: string
  event: string
  payload: any
  ref?: string | null
  join_ref?: string | null
}

const OPEN = 1
const DEFAULT_DELAYS = [1000, 2000, 5000, 10000]

export class RealtimeClient {
  private ws: WebSocketLike | null = null
  private channels: RealtimeChannel[] = []
  private ref = 0
  private pending = new Map<string, { resolve: (v: { status: string; response: any }) => void; timer: ReturnType<typeof setTimeout> }>()
  private opening: Promise<void> | null = null
  private heartbeat: ReturnType<typeof setInterval> | null = null
  private heartbeatRef: string | null = null
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null
  private attempts = 0
  private wanted = false
  private token: string | undefined

  constructor(readonly init: RealtimeInit) {}

  /** @internal */
  nextRef(): string {
    return String(++this.ref)
  }

  private wsUrl(): string {
    const u = new URL(joinUrl(this.init.url, 'realtime/v1/websocket'))
    u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:'
    u.searchParams.set('apikey', this.init.key)
    u.searchParams.set('vsn', '1.0.0')
    return u.toString()
  }

  private transport(): new (url: string) => WebSocketLike {
    const t = this.init.options.transport ?? (globalThis as { WebSocket?: new (url: string) => WebSocketLike }).WebSocket
    if (!t) throw new Error('kilerstack: no WebSocket in this runtime. Pass `realtime: { transport: WebSocket }` (for example from the "ws" package).')
    return t
  }

  isConnected(): boolean {
    return this.ws?.readyState === OPEN
  }

  /** Open the socket. `channel.subscribe()` calls this for you. */
  connect(): Promise<void> {
    this.wanted = true
    if (this.isConnected()) return Promise.resolve()
    if (this.opening) return this.opening
    this.opening = new Promise<void>((resolve, reject) => {
      let ws: WebSocketLike
      try {
        ws = new (this.transport())(this.wsUrl())
      } catch (e) {
        this.opening = null
        reject(e)
        return
      }
      this.ws = ws
      ws.onopen = () => {
        this.opening = null
        this.attempts = 0
        this.startHeartbeat()
        resolve()
        for (const ch of this.channels) ch.onSocketOpen()
      }
      ws.onerror = () => {
        /* the close event follows and handles it */
      }
      ws.onclose = (ev) => {
        const wasOpening = this.opening !== null
        this.opening = null
        this.stopHeartbeat()
        if (this.ws === ws) this.ws = null
        for (const p of this.pending.values()) {
          clearTimeout(p.timer)
          p.resolve({ status: 'error', response: { reason: 'socket closed' } })
        }
        this.pending.clear()
        if (wasOpening) reject(new Error(`WebSocket closed before it opened${ev?.reason ? `: ${ev.reason}` : ''}`))
        for (const ch of this.channels) ch.onSocketClose()
        this.scheduleReconnect()
      }
      ws.onmessage = (ev) => this.onMessage(ev.data)
    })
    // A rejection here is also reported to the caller through the returned promise. Avoid an unhandled rejection from the shared one.
    this.opening.catch(() => {})
    return this.opening
  }

  /** Close the socket and stop reconnecting. Channels stay in the list. */
  disconnect(): void {
    this.wanted = false
    if (this.reconnectTimer) clearTimeout(this.reconnectTimer)
    this.reconnectTimer = null
    this.stopHeartbeat()
    const ws = this.ws
    this.ws = null
    this.opening = null
    try {
      ws?.close(1000, 'client disconnect')
    } catch {
      /* ignore */
    }
    for (const p of this.pending.values()) {
      clearTimeout(p.timer)
      p.resolve({ status: 'error', response: { reason: 'socket closed' } })
    }
    this.pending.clear()
    for (const ch of this.channels) ch.onSocketClose(true)
  }

  private scheduleReconnect(): void {
    if (!this.wanted || this.reconnectTimer || this.channels.every((c) => !c.wantsJoin())) return
    const delays = this.init.options.reconnectDelaysMs ?? DEFAULT_DELAYS
    const delay = delays[Math.min(this.attempts, delays.length - 1)] ?? 1000
    this.attempts++
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null
      this.connect().catch(() => {
        /* onclose schedules the next try */
      })
    }, delay)
    ;(this.reconnectTimer as { unref?: () => void }).unref?.()
  }

  private startHeartbeat(): void {
    this.stopHeartbeat()
    const every = this.init.options.heartbeatIntervalMs ?? 25000
    this.heartbeat = setInterval(() => {
      if (!this.isConnected()) return
      if (this.heartbeatRef) {
        // The last heartbeat got no answer: the link is dead.
        this.heartbeatRef = null
        try {
          this.ws?.close(4000, 'heartbeat timeout')
        } catch {
          /* ignore */
        }
        return
      }
      this.heartbeatRef = this.nextRef()
      this.sendFrame({ topic: 'phoenix', event: 'heartbeat', payload: {}, ref: this.heartbeatRef })
    }, every)
    ;(this.heartbeat as { unref?: () => void }).unref?.()
  }

  private stopHeartbeat(): void {
    if (this.heartbeat) clearInterval(this.heartbeat)
    this.heartbeat = null
    this.heartbeatRef = null
  }

  private sendFrame(f: Frame): void {
    this.ws?.send(JSON.stringify({ topic: f.topic, event: f.event, payload: f.payload, ref: f.ref ?? null, join_ref: f.join_ref ?? null }))
  }

  /** @internal Send a frame and wait for its reply. */
  push(topic: string, event: string, payload: unknown, joinRef: string | null, timeoutMs = 10000): Promise<{ status: string; response: any }> {
    return new Promise((resolve) => {
      if (!this.isConnected()) return resolve({ status: 'error', response: { reason: 'not connected' } })
      const ref = this.nextRef()
      const timer = setTimeout(() => {
        this.pending.delete(ref)
        resolve({ status: 'timeout', response: {} })
      }, timeoutMs)
      ;(timer as { unref?: () => void }).unref?.()
      this.pending.set(ref, { resolve, timer })
      try {
        this.sendFrame({ topic, event, payload, ref, join_ref: joinRef })
      } catch (e) {
        clearTimeout(timer)
        this.pending.delete(ref)
        resolve({ status: 'error', response: { reason: messageOf(e) } })
      }
    })
  }

  /** @internal Send a frame and do not wait. */
  pushNoReply(topic: string, event: string, payload: unknown, joinRef: string | null): boolean {
    if (!this.isConnected()) return false
    try {
      this.sendFrame({ topic, event, payload, ref: this.nextRef(), join_ref: joinRef })
      return true
    } catch {
      return false
    }
  }

  private onMessage(data: unknown): void {
    let f: Frame
    try {
      f = JSON.parse(typeof data === 'string' ? data : new TextDecoder().decode(data as ArrayBuffer)) as Frame
    } catch {
      return
    }
    if (f.topic === 'phoenix') {
      if (f.ref && f.ref === this.heartbeatRef) this.heartbeatRef = null
    }
    if (f.event === 'phx_reply' && f.ref) {
      if (f.ref === this.heartbeatRef) this.heartbeatRef = null
      const p = this.pending.get(f.ref)
      if (p) {
        clearTimeout(p.timer)
        this.pending.delete(f.ref)
        p.resolve({ status: f.payload?.status ?? 'error', response: f.payload?.response ?? {} })
      }
      return
    }
    for (const ch of this.channels) if (ch.topic === f.topic) ch.onFrame(f)
  }

  // ---- public API ----------------------------------------------------

  /** Create a channel. `name` is the room name, for example `room-1`. */
  channel(name: string, config: ChannelConfig = {}): RealtimeChannel {
    const topic = `realtime:${name}`
    const existing = this.channels.find((c) => c.topic === topic && !c.isDone())
    if (existing) return existing
    const ch = new RealtimeChannel(this, name, topic, config)
    this.channels.push(ch)
    return ch
  }

  getChannels(): RealtimeChannel[] {
    return [...this.channels]
  }

  async removeChannel(ch: RealtimeChannel): Promise<'ok' | 'timed out' | 'error'> {
    const r = await ch.unsubscribe()
    this.channels = this.channels.filter((c) => c !== ch)
    if (this.channels.length === 0) this.disconnect()
    return r
  }

  async removeAllChannels(): Promise<('ok' | 'timed out' | 'error')[]> {
    const out = await Promise.all([...this.channels].map((c) => c.unsubscribe()))
    this.channels = []
    this.disconnect()
    return out
  }

  /** Give the socket a new access token. Joined channels send it to the server. Call it again after a refresh. */
  async setAuth(token?: string): Promise<void> {
    this.token = token
    for (const ch of this.channels) ch.sendToken(token)
  }

  /** @internal The token for a join: the one from `setAuth`, else the session token, else the key. */
  async currentToken(): Promise<string> {
    return this.token ?? (await this.init.accessToken()) ?? this.init.key
  }
}

export class RealtimeChannel {
  state: 'closed' | 'joining' | 'joined' | 'leaving' | 'errored' = 'closed'
  private bindings: Binding[] = []
  private joinRef: string | null = null
  private statusCb: ((s: SubscribeStatus, err?: Error) => void) | null = null
  private presence: PresenceState = {}
  private wanted = false
  private rejoinTimer: ReturnType<typeof setTimeout> | null = null
  private joinTimeout = 10000
  private subscribedOnce = false

  /** @internal */
  constructor(private readonly rt: RealtimeClient, readonly name: string, readonly topic: string, private readonly config: ChannelConfig) {}

  // ---- listeners -----------------------------------------------------

  on(type: 'broadcast', filter: { event: string }, cb: (p: { type: 'broadcast'; event: string; payload: any }) => void): this
  on(type: 'presence', filter: { event: 'sync' }, cb: () => void): this
  on(type: 'presence', filter: { event: 'join' }, cb: (p: { key: string; newPresences: PresenceMeta[]; currentPresences: PresenceMeta[] }) => void): this
  on(type: 'presence', filter: { event: 'leave' }, cb: (p: { key: string; leftPresences: PresenceMeta[]; currentPresences: PresenceMeta[] }) => void): this
  on<T = Record<string, any>>(type: 'postgres_changes', filter: PostgresChangesFilter, cb: (p: PostgresChangePayload<T>) => void): this
  on(type: 'system', filter: Record<string, never>, cb: (p: { status: string; message: string; extension: string; channel: string }) => void): this
  on(type: string, filter: any, cb: any): this {
    if (this.subscribedOnce && type === 'postgres_changes') throw new Error('kilerstack: add postgres_changes listeners before subscribe()')
    if (type === 'broadcast') this.bindings.push({ type, event: filter?.event ?? '*', cb })
    else if (type === 'presence') this.bindings.push({ type, event: filter.event, cb })
    else if (type === 'postgres_changes') this.bindings.push({ type, filter, cb })
    else if (type === 'system') this.bindings.push({ type, cb })
    else throw new Error(`kilerstack: unknown listener type "${type}"`)
    return this
  }

  // ---- subscribe -----------------------------------------------------

  subscribe(cb?: (status: SubscribeStatus, err?: Error) => void, timeoutMs?: number): this {
    this.statusCb = cb ?? null
    this.joinTimeout = timeoutMs ?? this.rt.init.options.timeoutMs ?? 10000
    this.wanted = true
    this.subscribedOnce = true
    this.rt.connect().then(
      () => this.join(),
      (e: unknown) => {
        this.state = 'errored'
        this.statusCb?.('CHANNEL_ERROR', e instanceof Error ? e : new Error(String(e)))
      },
    )
    return this
  }

  /** @internal True when the channel was subscribed and has since been closed. A new `channel()` call then makes a fresh one. */
  isDone(): boolean {
    return this.subscribedOnce && this.state === 'closed' && !this.wanted
  }

  /** @internal */
  wantsJoin(): boolean {
    return this.wanted
  }

  private async join(): Promise<void> {
    if (!this.wanted || this.state === 'joining' || this.state === 'joined') return
    this.state = 'joining'
    const joinRef = this.rt.nextRef()
    this.joinRef = joinRef
    const pg = this.bindings.filter((b): b is Extract<Binding, { type: 'postgres_changes' }> => b.type === 'postgres_changes')
    const presenceListener = this.bindings.some((b) => b.type === 'presence')
    const payload = {
      config: {
        broadcast: { ack: this.config.broadcast?.ack ?? false, self: this.config.broadcast?.self ?? false },
        presence: { key: this.config.presence?.key ?? '', enabled: presenceListener },
        postgres_changes: pg.map((b) => b.filter),
        private: this.config.private ?? false,
      },
      access_token: await this.rt.currentToken(),
    }
    // push() uses the join ref as the frame ref too, as Phoenix expects for a join.
    const r = await this.rt.push(this.topic, 'phx_join', payload, joinRef, this.joinTimeout)
    if (this.joinRef !== joinRef || !this.wanted) return
    if (r.status === 'ok') {
      const list: { id: number; event: string; schema: string; table?: string; filter?: string }[] = r.response?.postgres_changes ?? []
      // The server answers in the order we sent. Match by position, then check the filter.
      pg.forEach((b, i) => {
        const s = list[i]
        if (s && s.event === b.filter.event && s.schema === b.filter.schema) b.id = s.id
      })
      this.state = 'joined'
      this.attempts = 0
      this.statusCb?.('SUBSCRIBED')
    } else if (r.status === 'timeout') {
      this.state = 'errored'
      this.statusCb?.('TIMED_OUT')
      this.scheduleRejoin()
    } else {
      this.state = 'errored'
      this.statusCb?.('CHANNEL_ERROR', new Error(typeof r.response?.reason === 'string' ? r.response.reason : JSON.stringify(r.response)))
      // A join the server refused (bad token, no policy) will not work again by itself.
    }
  }

  private attempts = 0
  private scheduleRejoin(): void {
    if (!this.wanted || this.rejoinTimer) return
    const delays = this.rt.init.options.reconnectDelaysMs ?? DEFAULT_DELAYS
    const delay = delays[Math.min(this.attempts, delays.length - 1)] ?? 1000
    this.attempts++
    this.rejoinTimer = setTimeout(() => {
      this.rejoinTimer = null
      this.state = 'closed'
      if (this.rt.isConnected()) void this.join()
    }, delay)
    ;(this.rejoinTimer as { unref?: () => void }).unref?.()
  }

  /** @internal */
  onSocketOpen(): void {
    if (this.wanted && (this.state === 'errored' || this.state === 'closed')) {
      this.state = 'closed'
      void this.join()
    }
  }

  /** @internal */
  onSocketClose(manual = false): void {
    if (this.state === 'joined' || this.state === 'joining') {
      this.state = manual ? 'closed' : 'errored'
      this.presence = {}
      if (!manual) this.statusCb?.('CHANNEL_ERROR', new Error('The socket closed'))
    }
  }

  /** @internal */
  sendToken(token?: string): void {
    if (this.state !== 'joined') return
    this.rt.pushNoReply(this.topic, 'access_token', { access_token: token ?? this.rt.init.key }, this.joinRef)
  }

  async unsubscribe(timeoutMs = 5000): Promise<'ok' | 'timed out' | 'error'> {
    this.wanted = false
    if (this.rejoinTimer) clearTimeout(this.rejoinTimer)
    this.rejoinTimer = null
    if (this.state === 'closed' || this.state === 'errored' || !this.rt.isConnected()) {
      this.state = 'closed'
      this.statusCb?.('CLOSED')
      return 'ok'
    }
    this.state = 'leaving'
    const r = await this.rt.push(this.topic, 'phx_leave', {}, this.joinRef, timeoutMs)
    this.state = 'closed'
    this.presence = {}
    this.statusCb?.('CLOSED')
    return r.status === 'ok' ? 'ok' : r.status === 'timeout' ? 'timed out' : 'error'
  }

  // ---- send ----------------------------------------------------------

  /**
   * Send a broadcast message. Joined channels use the socket. Others use `POST /realtime/v1/api/broadcast`.
   * With `config.broadcast.ack` the result tells whether the server took the message.
   */
  async send(msg: { type: 'broadcast'; event: string; payload?: unknown }): Promise<PushStatus> {
    if (this.state === 'joined') {
      const body = { type: 'broadcast', event: msg.event, payload: msg.payload ?? {} }
      if (this.config.broadcast?.ack) {
        const r = await this.rt.push(this.topic, 'broadcast', body, this.joinRef, this.joinTimeout)
        return r.status === 'ok' ? 'ok' : r.status === 'timeout' ? 'timed out' : 'error'
      }
      return this.rt.pushNoReply(this.topic, 'broadcast', body, this.joinRef) ? 'ok' : 'error'
    }
    return this.httpSend(msg)
  }

  private async httpSend(msg: { event: string; payload?: unknown }): Promise<PushStatus> {
    const i = this.rt.init
    const { signal, cleanup } = makeSignal(null, i.timeoutMs ?? 10000)
    try {
      const token = (await i.accessToken()) ?? i.key
      const res = await i.fetch(joinUrl(i.url, 'realtime/v1/api/broadcast'), {
        method: 'POST',
        headers: { ...i.headers, apikey: i.key, Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
        body: JSON.stringify({ messages: [{ topic: this.name, event: msg.event, payload: msg.payload ?? {}, private: this.config.private ?? false }] }),
        signal,
      })
      await res.text()
      return res.status === 202 || res.status === 200 ? 'ok' : 'error'
    } catch (e) {
      return (e as Error)?.name === 'AbortError' || (e as Error)?.name === 'TimeoutError' ? 'timed out' : 'error'
    } finally {
      cleanup()
    }
  }

  /** Share your state with the channel. Call again to replace it. */
  async track(payload: Record<string, unknown>, timeoutMs = 10000): Promise<PushStatus> {
    if (this.state !== 'joined') return 'error'
    const r = await this.rt.push(this.topic, 'presence', { type: 'presence', event: 'track', payload }, this.joinRef, timeoutMs)
    return r.status === 'ok' ? 'ok' : r.status === 'timeout' ? 'timed out' : 'error'
  }

  async untrack(timeoutMs = 10000): Promise<PushStatus> {
    if (this.state !== 'joined') return 'error'
    const r = await this.rt.push(this.topic, 'presence', { type: 'presence', event: 'untrack' }, this.joinRef, timeoutMs)
    return r.status === 'ok' ? 'ok' : r.status === 'timeout' ? 'timed out' : 'error'
  }

  presenceState(): PresenceState {
    return JSON.parse(JSON.stringify(this.presence)) as PresenceState
  }

  // ---- incoming ------------------------------------------------------

  /** @internal */
  onFrame(f: Frame): void {
    switch (f.event) {
      case 'broadcast': {
        const p = f.payload as { type?: string; event?: string; payload?: unknown }
        for (const b of this.bindings) {
          if (b.type === 'broadcast' && (b.event === '*' || b.event === p.event)) b.cb({ type: 'broadcast', event: p.event ?? '', payload: p.payload })
        }
        break
      }
      case 'presence_state': {
        this.presence = {}
        for (const [key, v] of Object.entries(f.payload as Record<string, { metas: Record<string, unknown>[] }>)) this.presence[key] = v.metas.map(toMeta)
        this.fire('sync', undefined)
        break
      }
      case 'presence_diff': {
        const d = f.payload as { joins: Record<string, { metas: Record<string, unknown>[] }>; leaves: Record<string, { metas: Record<string, unknown>[] }> }
        for (const [key, v] of Object.entries(d.leaves ?? {})) {
          const left = v.metas.map(toMeta)
          const refs = new Set(left.map((m) => m.presence_ref))
          const remaining = (this.presence[key] ?? []).filter((m) => !refs.has(m.presence_ref))
          if (remaining.length) this.presence[key] = remaining
          else delete this.presence[key]
          this.fire('leave', { key, leftPresences: left, currentPresences: remaining })
        }
        for (const [key, v] of Object.entries(d.joins ?? {})) {
          const added = v.metas.map(toMeta)
          const cur = this.presence[key] ?? []
          const have = new Set(cur.map((m) => m.presence_ref))
          this.presence[key] = [...cur, ...added.filter((m) => !have.has(m.presence_ref))]
          this.fire('join', { key, newPresences: added, currentPresences: cur })
        }
        this.fire('sync', undefined)
        break
      }
      case 'postgres_changes': {
        const ids: number[] = f.payload?.ids ?? []
        const d = f.payload?.data ?? {}
        const out: PostgresChangePayload = { schema: d.schema, table: d.table, commit_timestamp: d.commit_timestamp, eventType: d.type, new: d.record ?? {}, old: d.old_record ?? {}, errors: d.errors ?? null }
        for (const b of this.bindings) if (b.type === 'postgres_changes' && b.id !== undefined && ids.includes(b.id)) b.cb(out)
        break
      }
      case 'system': {
        const p = f.payload as { status?: string; extension?: string; message?: string }
        for (const b of this.bindings) if (b.type === 'system') b.cb(p)
        if (p?.status === 'error' && p.extension === 'postgres_changes') this.statusCb?.('CHANNEL_ERROR', new Error(p.message ?? 'postgres_changes failed'))
        break
      }
      case 'phx_close':
        if (this.state !== 'leaving') {
          const was = this.state
          this.state = 'closed'
          this.wanted = false
          if (was !== 'closed') this.statusCb?.('CLOSED')
        }
        break
      case 'phx_error':
        this.state = 'errored'
        this.statusCb?.('CHANNEL_ERROR', new Error('The server reported a channel error'))
        this.scheduleRejoin()
        break
    }
  }

  private fire(event: 'sync' | 'join' | 'leave', arg: unknown): void {
    for (const b of this.bindings) if (b.type === 'presence' && b.event === event) b.cb(arg)
  }
}

function toMeta(m: Record<string, unknown>): PresenceMeta {
  const { phx_ref, phx_ref_prev: _prev, ...rest } = m
  return { presence_ref: String(phx_ref ?? ''), ...rest }
}
