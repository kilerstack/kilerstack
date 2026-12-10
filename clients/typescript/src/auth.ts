import { AuthError, isAbortError, messageOf } from './errors.js'
import { type FetchLike, decodeJwt, joinUrl, makeSignal, readBody, toQuery } from './http.js'
import type {
  AuthChangeEvent,
  AuthResult,
  Factor,
  Session,
  SessionStorage,
  User,
} from './types.js'

export class MemoryStorage implements SessionStorage {
  private m = new Map<string, string>()
  getItem(k: string) {
    return this.m.get(k) ?? null
  }
  setItem(k: string, v: string) {
    this.m.set(k, v)
  }
  removeItem(k: string) {
    this.m.delete(k)
  }
}

/** localStorage when the browser has it, else memory. Reads and writes never throw. */
export function defaultStorage(): SessionStorage {
  try {
    const ls = (globalThis as { localStorage?: Storage }).localStorage
    if (ls) {
      const probe = '__kilerstack_probe__'
      ls.setItem(probe, '1')
      ls.removeItem(probe)
      return {
        getItem: (k) => {
          try {
            return ls.getItem(k)
          } catch {
            return null
          }
        },
        setItem: (k, v) => {
          try {
            ls.setItem(k, v)
          } catch {
            /* quota or privacy mode */
          }
        },
        removeItem: (k) => {
          try {
            ls.removeItem(k)
          } catch {
            /* ignore */
          }
        },
      }
    }
  } catch {
    /* no localStorage */
  }
  return new MemoryStorage()
}

export interface AuthClientInit {
  /** Project URL. Auth lives under `<url>/auth/v1`. */
  url: string
  key: string
  fetch: FetchLike
  headers: Record<string, string>
  autoRefreshToken: boolean
  persistSession: boolean
  storage: SessionStorage
  storageKey: string
  timeoutMs?: number
}

type Listener = (event: AuthChangeEvent, session: Session | null) => void | Promise<void>

interface Raw {
  status: number
  headers: Headers
  body: unknown
}

/** Seconds before expiry when the client refreshes the token. */
const REFRESH_MARGIN_S = 60

export class AuthClient {
  readonly admin: AuthAdminClient
  readonly mfa: AuthMFA
  private readonly base: string
  private session: Session | null = null
  private loaded = false
  private loading: Promise<void> | null = null
  private timer: ReturnType<typeof setTimeout> | null = null
  private refreshing: Promise<AuthResult<{ session: Session | null; user: User | null }>> | null = null
  private listeners = new Map<symbol, Listener>()
  private autoRefresh: boolean

  constructor(private readonly o: AuthClientInit) {
    this.base = joinUrl(o.url, 'auth/v1')
    this.autoRefresh = o.autoRefreshToken
    this.admin = new AuthAdminClient(this.base, o.key, o.fetch, o.headers, o.timeoutMs)
    this.mfa = new AuthMFA(this)
  }

  // ---- low level -----------------------------------------------------

  /** @internal */
  async raw(method: string, path: string, opts: { body?: unknown; jwt?: string; query?: Record<string, string | undefined> } = {}): Promise<Raw> {
    const url = this.base + path + (opts.query ? toQuery(opts.query) : '')
    const headers: Record<string, string> = { ...this.o.headers, apikey: this.o.key, Authorization: `Bearer ${opts.jwt ?? this.o.key}` }
    if (opts.body !== undefined) headers['Content-Type'] = 'application/json;charset=UTF-8'
    const { signal, cleanup } = makeSignal(undefined, this.o.timeoutMs)
    try {
      const res = await this.o.fetch(url, { method, headers, body: opts.body === undefined ? undefined : JSON.stringify(opts.body), signal })
      const body = await readBody(res)
      if (!res.ok) throw toAuthError(res.status, body)
      return { status: res.status, headers: res.headers, body }
    } catch (e) {
      if (e instanceof AuthError) throw e
      throw new AuthError(isAbortError(e) ? 'The request was aborted' : `Failed to reach the auth service: ${messageOf(e)}`, 0, 'unexpected_failure')
    } finally {
      cleanup()
    }
  }

  private async call<T>(fn: () => Promise<T>): Promise<AuthResult<T>> {
    try {
      return { data: await fn(), error: null }
    } catch (e) {
      if (e instanceof AuthError) return { data: null, error: e }
      return { data: null, error: new AuthError(messageOf(e), 0, 'unexpected_failure') }
    }
  }

  // ---- session store -------------------------------------------------

  private async load(): Promise<void> {
    if (this.loaded) return
    this.loading ??= (async () => {
      if (this.o.persistSession) {
        try {
          const s = await this.o.storage.getItem(this.o.storageKey)
          if (s) {
            const parsed = JSON.parse(s) as Session
            if (parsed && typeof parsed.access_token === 'string' && typeof parsed.refresh_token === 'string') {
              this.session = withExpiry(parsed)
              this.schedule()
            }
          }
        } catch {
          /* a broken stored value counts as no session */
        }
      }
      this.loaded = true
    })()
    await this.loading
  }

  private async save(session: Session, event: AuthChangeEvent): Promise<Session> {
    const s = withExpiry(session)
    this.session = s
    this.loaded = true
    if (this.o.persistSession) await this.o.storage.setItem(this.o.storageKey, JSON.stringify(s))
    this.schedule()
    await this.emit(event, s)
    return s
  }

  private async clear(event: AuthChangeEvent | null): Promise<void> {
    this.session = null
    this.loaded = true
    if (this.timer) clearTimeout(this.timer)
    this.timer = null
    if (this.o.persistSession) await this.o.storage.removeItem(this.o.storageKey)
    if (event) await this.emit(event, null)
  }

  private async emit(event: AuthChangeEvent, session: Session | null): Promise<void> {
    for (const l of [...this.listeners.values()]) {
      try {
        await l(event, session)
      } catch {
        /* a listener error must not break the client */
      }
    }
  }

  private schedule(): void {
    if (this.timer) clearTimeout(this.timer)
    this.timer = null
    const s = this.session
    if (!this.autoRefresh || !s?.expires_at) return
    const lifetime = s.expires_in || 3600
    const margin = Math.min(REFRESH_MARGIN_S, lifetime / 2)
    const delay = Math.max(0, s.expires_at * 1000 - Date.now() - margin * 1000)
    this.timer = setTimeout(() => {
      void this.refreshSession().catch(() => {})
    }, Math.min(delay, 2 ** 31 - 1))
    ;(this.timer as { unref?: () => void }).unref?.()
  }

  /** Turn automatic refresh on. It is on by default. */
  startAutoRefresh(): void {
    this.autoRefresh = true
    this.schedule()
  }
  /** Turn automatic refresh off and clear the timer. A later `getSession()` still refreshes an expired token. */
  stopAutoRefresh(): void {
    this.autoRefresh = false
    if (this.timer) clearTimeout(this.timer)
    this.timer = null
  }

  /** The access token for other services, or `undefined` when nobody is signed in. @internal */
  async accessToken(): Promise<string | undefined> {
    const { data } = await this.getSession()
    return data.session?.access_token
  }

  // ---- public API ----------------------------------------------------

  onAuthStateChange(cb: Listener): { data: { subscription: { id: symbol; unsubscribe: () => void } } } {
    const id = Symbol('auth-listener')
    this.listeners.set(id, cb)
    void (async () => {
      await this.load()
      if (this.listeners.has(id)) {
        try {
          await cb('INITIAL_SESSION', this.session)
        } catch {
          /* ignore */
        }
      }
    })()
    return { data: { subscription: { id, unsubscribe: () => void this.listeners.delete(id) } } }
  }

  async getSession(): Promise<{ data: { session: Session | null }; error: AuthError | null }> {
    await this.load()
    const s = this.session
    if (s && s.expires_at && s.expires_at * 1000 - Date.now() < 10_000) {
      const r = await this.refreshSession()
      if (r.error) return { data: { session: null }, error: r.error }
      return { data: { session: r.data.session }, error: null }
    }
    return { data: { session: s }, error: null }
  }

  signUp(c: { email?: string; phone?: string; password: string; options?: { data?: Record<string, unknown>; emailRedirectTo?: string; captchaToken?: string; channel?: 'sms' | 'whatsapp' } }): Promise<AuthResult<{ user: User | null; session: Session | null }>> {
    return this.call(async () => {
      if (!c.email && !c.phone) throw new AuthError('signUp needs an email or a phone number', 0, 'validation_failed')
      const r = await this.raw('POST', '/signup', {
        query: { redirect_to: c.options?.emailRedirectTo },
        body: { email: c.email, phone: c.phone, password: c.password, data: c.options?.data ?? {}, channel: c.options?.channel, gotrue_meta_security: { captcha_token: c.options?.captchaToken } },
      })
      return this.fromSessionOrUser(r.body, 'SIGNED_IN')
    })
  }

  signInAnonymously(o: { data?: Record<string, unknown>; captchaToken?: string } = {}): Promise<AuthResult<{ user: User | null; session: Session | null }>> {
    return this.call(async () => {
      const r = await this.raw('POST', '/signup', { body: { data: o.data ?? {}, gotrue_meta_security: { captcha_token: o.captchaToken } } })
      return this.fromSessionOrUser(r.body, 'SIGNED_IN')
    })
  }

  signInWithPassword(c: { email?: string; phone?: string; password: string; options?: { captchaToken?: string } }): Promise<AuthResult<{ user: User; session: Session }>> {
    return this.call(async () => {
      if (!c.email && !c.phone) throw new AuthError('signInWithPassword needs an email or a phone number', 0, 'validation_failed')
      const r = await this.raw('POST', '/token', { query: { grant_type: 'password' }, body: { email: c.email, phone: c.phone, password: c.password, gotrue_meta_security: { captcha_token: c.options?.captchaToken } } })
      const session = await this.save(r.body as Session, 'SIGNED_IN')
      return { user: session.user, session }
    })
  }

  signInWithIdToken(c: { provider: string; token: string; nonce?: string; access_token?: string }): Promise<AuthResult<{ user: User; session: Session }>> {
    return this.call(async () => {
      const r = await this.raw('POST', '/token', { query: { grant_type: 'id_token' }, body: { provider: c.provider, id_token: c.token, nonce: c.nonce, access_token: c.access_token } })
      const session = await this.save(r.body as Session, 'SIGNED_IN')
      return { user: session.user, session }
    })
  }

  /** Send a magic link or a one-time code. Verify a code with `verifyOtp`. */
  signInWithOtp(c: { email?: string; phone?: string; options?: { emailRedirectTo?: string; shouldCreateUser?: boolean; data?: Record<string, unknown>; captchaToken?: string; channel?: 'sms' | 'whatsapp' } }): Promise<AuthResult<{ user: null; session: null; messageId?: string | null }>> {
    return this.call(async () => {
      if (!c.email && !c.phone) throw new AuthError('signInWithOtp needs an email or a phone number', 0, 'validation_failed')
      const r = await this.raw('POST', '/otp', {
        query: { redirect_to: c.options?.emailRedirectTo },
        body: { email: c.email, phone: c.phone, data: c.options?.data ?? {}, create_user: c.options?.shouldCreateUser ?? true, channel: c.options?.channel, gotrue_meta_security: { captcha_token: c.options?.captchaToken } },
      })
      const id = (r.body as { message_id?: string } | null)?.message_id ?? null
      return { user: null, session: null, messageId: id }
    })
  }

  verifyOtp(p: { email?: string; phone?: string; token?: string; token_hash?: string; type: 'signup' | 'magiclink' | 'recovery' | 'invite' | 'email' | 'email_change' | 'sms' | 'phone_change' }): Promise<AuthResult<{ user: User | null; session: Session | null }>> {
    return this.call(async () => {
      const r = await this.raw('POST', '/verify', { body: { email: p.email, phone: p.phone, token: p.token, token_hash: p.token_hash, type: p.type } })
      const out = await this.fromSessionOrUser(r.body, p.type === 'recovery' ? 'PASSWORD_RECOVERY' : 'SIGNED_IN')
      return out
    })
  }

  /** Build the URL that starts an OAuth sign-in. Open it in a browser. The client does not open it. */
  signInWithOAuth(c: { provider: string; options?: { redirectTo?: string; scopes?: string; queryParams?: Record<string, string> } }): { data: { provider: string; url: string }; error: null } {
    const q = new URLSearchParams({ provider: c.provider })
    if (c.options?.redirectTo) q.set('redirect_to', c.options.redirectTo)
    if (c.options?.scopes) q.set('scopes', c.options.scopes)
    for (const [k, v] of Object.entries(c.options?.queryParams ?? {})) q.set(k, v)
    return { data: { provider: c.provider, url: `${this.base}/authorize?${q.toString()}` }, error: null }
  }

  /**
   * Read the session from the URL an OAuth or magic-link flow redirected to.
   * It handles `#access_token=...&refresh_token=...` (implicit flow).
   */
  setSessionFromUrl(url: string): Promise<AuthResult<{ session: Session; user: User }>> {
    return this.call(async () => {
      const u = new URL(url)
      const p = new URLSearchParams(u.hash.replace(/^#/, '') || u.search)
      const err = p.get('error_description') ?? p.get('error')
      if (err) throw new AuthError(err, 0, p.get('error_code') ?? 'oauth_error')
      const access = p.get('access_token')
      const refresh = p.get('refresh_token')
      if (!access || !refresh) throw new AuthError('The URL has no access_token and refresh_token', 0, 'no_session_in_url')
      const r = await this.setSession({ access_token: access, refresh_token: refresh })
      if (r.error) throw r.error
      return { session: r.data.session as Session, user: r.data.user as User }
    })
  }

  signOut(o: { scope?: 'global' | 'local' | 'others' } = {}): Promise<{ error: AuthError | null }> {
    return (async () => {
      await this.load()
      const token = this.session?.access_token
      let error: AuthError | null = null
      if (token && (o.scope ?? 'global') !== 'local') {
        try {
          await this.raw('POST', '/logout', { jwt: token, query: { scope: o.scope } })
        } catch (e) {
          // 401, 403 and 404 mean the session is gone already. Anything else is worth reporting.
          if (e instanceof AuthError && ![401, 403, 404].includes(e.status ?? 0)) error = e
        }
      }
      if (o.scope !== 'others') await this.clear('SIGNED_OUT')
      return { error }
    })()
  }

  getUser(jwt?: string): Promise<AuthResult<{ user: User }>> {
    return this.call(async () => {
      const token = jwt ?? (await this.getSession()).data.session?.access_token
      if (!token) throw new AuthError('Auth session missing', 400, 'session_not_found')
      const r = await this.raw('GET', '/user', { jwt: token })
      return { user: r.body as User }
    })
  }

  updateUser(a: { email?: string; phone?: string; password?: string; nonce?: string; data?: Record<string, unknown> }, o: { emailRedirectTo?: string } = {}): Promise<AuthResult<{ user: User }>> {
    return this.call(async () => {
      const s = (await this.getSession()).data.session
      if (!s) throw new AuthError('Auth session missing', 400, 'session_not_found')
      const r = await this.raw('PUT', '/user', { jwt: s.access_token, query: { redirect_to: o.emailRedirectTo }, body: a })
      const user = r.body as User
      await this.save({ ...s, user }, 'USER_UPDATED')
      return { user }
    })
  }

  resetPasswordForEmail(email: string, o: { redirectTo?: string; captchaToken?: string } = {}): Promise<AuthResult<Record<string, never>>> {
    return this.call(async () => {
      await this.raw('POST', '/recover', { query: { redirect_to: o.redirectTo }, body: { email, gotrue_meta_security: { captcha_token: o.captchaToken } } })
      return {}
    })
  }

  resend(p: { type: 'signup' | 'email_change' | 'sms' | 'phone_change'; email?: string; phone?: string; options?: { emailRedirectTo?: string; captchaToken?: string } }): Promise<AuthResult<{ messageId?: string | null }>> {
    return this.call(async () => {
      const r = await this.raw('POST', '/resend', { query: { redirect_to: p.options?.emailRedirectTo }, body: { type: p.type, email: p.email, phone: p.phone, gotrue_meta_security: { captcha_token: p.options?.captchaToken } } })
      return { messageId: (r.body as { message_id?: string } | null)?.message_id ?? null }
    })
  }

  /** Use tokens you got elsewhere. An expired access token is refreshed with the refresh token. */
  setSession(t: { access_token: string; refresh_token: string }): Promise<AuthResult<{ session: Session | null; user: User | null }>> {
    return this.call(async () => {
      const claims = decodeJwt(t.access_token)
      if (!claims) throw new AuthError('The access token is not a JWT', 400, 'bad_jwt')
      const exp = typeof claims.exp === 'number' ? claims.exp : 0
      if (exp * 1000 - Date.now() <= 10_000) {
        const r = await this.doRefresh(t.refresh_token)
        return { session: r, user: r.user }
      }
      const u = await this.raw('GET', '/user', { jwt: t.access_token })
      const session = await this.save({ access_token: t.access_token, refresh_token: t.refresh_token, token_type: 'bearer', expires_in: Math.max(0, exp - Math.floor(Date.now() / 1000)), expires_at: exp, user: u.body as User }, 'SIGNED_IN')
      return { session, user: session.user }
    })
  }

  /** Refresh now. Without an argument it uses the stored refresh token. */
  refreshSession(current?: { refresh_token: string }): Promise<AuthResult<{ session: Session | null; user: User | null }>> {
    if (this.refreshing && !current) return this.refreshing
    const p = this.call(async () => {
      await this.load()
      const rt = current?.refresh_token ?? this.session?.refresh_token
      if (!rt) throw new AuthError('Auth session missing', 400, 'session_not_found')
      const s = await this.doRefresh(rt)
      return { session: s, user: s.user }
    })
    if (!current) {
      this.refreshing = p
      void p.finally(() => {
        if (this.refreshing === p) this.refreshing = null
      })
    }
    return p
  }

  private async doRefresh(refreshToken: string): Promise<Session> {
    try {
      const r = await this.raw('POST', '/token', { query: { grant_type: 'refresh_token' }, body: { refresh_token: refreshToken } })
      return await this.save(r.body as Session, 'TOKEN_REFRESHED')
    } catch (e) {
      // The server refused the token (revoked, reused, expired): the session is over. A network error keeps it.
      if (e instanceof AuthError && e.status && e.status >= 400 && e.status < 500) await this.clear('SIGNED_OUT')
      throw e
    }
  }

  private async fromSessionOrUser(body: unknown, event: AuthChangeEvent): Promise<{ user: User | null; session: Session | null }> {
    const b = body as Record<string, unknown> | null
    if (b && typeof b.access_token === 'string') {
      const session = await this.save(b as unknown as Session, event)
      return { user: session.user, session }
    }
    // A sign-up that needs a confirmation answers with the user and no tokens.
    const user = b && (b.user ? (b.user as User) : typeof b.id === 'string' ? (b as unknown as User) : null)
    return { user: user ?? null, session: null }
  }
}

function withExpiry(s: Session): Session {
  if (s.expires_at) return s
  return { ...s, expires_at: Math.floor(Date.now() / 1000) + (s.expires_in || 3600) }
}

export function toAuthError(status: number, body: unknown): AuthError {
  const b = (body && typeof body === 'object' ? body : {}) as Record<string, unknown>
  const msg = [b.msg, b.message, b.error_description, b.error].find((x) => typeof x === 'string') as string | undefined
  const code = [b.error_code, b.code].find((x) => typeof x === 'string') as string | undefined
  return new AuthError(msg ?? (typeof body === 'string' && body ? body : `Auth request failed with status ${status}`), status, code)
}

// ---- MFA ---------------------------------------------------------------

export class AuthMFA {
  constructor(private readonly auth: AuthClient) {}

  private async withToken<T>(fn: (jwt: string) => Promise<T>): Promise<AuthResult<T>> {
    try {
      const s = (await this.auth.getSession()).data.session
      if (!s) throw new AuthError('Auth session missing', 400, 'session_not_found')
      return { data: await fn(s.access_token), error: null }
    } catch (e) {
      return { data: null, error: e instanceof AuthError ? e : new AuthError(messageOf(e), 0, 'unexpected_failure') }
    }
  }

  enroll(p: { factorType?: 'totp'; friendlyName?: string; issuer?: string } = {}): Promise<AuthResult<{ id: string; type: 'totp'; totp: { qr_code: string; secret: string; uri: string } }>> {
    return this.withToken(async (jwt) => {
      const r = await this.auth.raw('POST', '/factors', { jwt, body: { factor_type: p.factorType ?? 'totp', friendly_name: p.friendlyName, issuer: p.issuer } })
      return r.body as { id: string; type: 'totp'; totp: { qr_code: string; secret: string; uri: string } }
    })
  }
  challenge(p: { factorId: string }): Promise<AuthResult<{ id: string; expires_at: number }>> {
    return this.withToken(async (jwt) => (await this.auth.raw('POST', `/factors/${encodeURIComponent(p.factorId)}/challenge`, { jwt, body: {} })).body as { id: string; expires_at: number })
  }
  /** On success the session upgrades to AAL2 and the client stores it. */
  verify(p: { factorId: string; challengeId: string; code: string }): Promise<AuthResult<Session>> {
    return this.withToken(async (jwt) => {
      const r = await this.auth.raw('POST', `/factors/${encodeURIComponent(p.factorId)}/verify`, { jwt, body: { challenge_id: p.challengeId, code: p.code } })
      await this.auth.setSession({ access_token: (r.body as Session).access_token, refresh_token: (r.body as Session).refresh_token })
      return r.body as Session
    })
  }
  async challengeAndVerify(p: { factorId: string; code: string }): Promise<AuthResult<Session>> {
    const c = await this.challenge({ factorId: p.factorId })
    if (c.error) return { data: null, error: c.error }
    return this.verify({ factorId: p.factorId, challengeId: c.data.id, code: p.code })
  }
  unenroll(p: { factorId: string }): Promise<AuthResult<{ id: string }>> {
    return this.withToken(async (jwt) => (await this.auth.raw('DELETE', `/factors/${encodeURIComponent(p.factorId)}`, { jwt })).body as { id: string })
  }
  async listFactors(): Promise<AuthResult<{ all: Factor[]; totp: Factor[] }>> {
    const u = await this.auth.getUser()
    if (u.error) return { data: null, error: u.error }
    const all = u.data.user.factors ?? []
    return { data: { all, totp: all.filter((f) => f.factor_type === 'totp' && f.status === 'verified') }, error: null }
  }
  async getAuthenticatorAssuranceLevel(): Promise<AuthResult<{ currentLevel: 'aal1' | 'aal2' | null; nextLevel: 'aal1' | 'aal2' | null; currentAuthenticationMethods: { method: string; timestamp: number }[] }>> {
    const s = (await this.auth.getSession()).data.session
    if (!s) return { data: { currentLevel: null, nextLevel: null, currentAuthenticationMethods: [] }, error: null }
    const claims = decodeJwt(s.access_token) ?? {}
    const cur = (claims.aal as 'aal1' | 'aal2' | undefined) ?? null
    const verified = (s.user.factors ?? []).filter((f) => f.status === 'verified')
    return { data: { currentLevel: cur, nextLevel: verified.length ? 'aal2' : cur, currentAuthenticationMethods: (claims.amr as { method: string; timestamp: number }[] | undefined) ?? [] }, error: null }
  }
}

// ---- Admin -------------------------------------------------------------

/** Admin calls need the service_role key. Never use them in a browser. */
export class AuthAdminClient {
  constructor(private readonly base: string, private readonly key: string, private readonly fetch: FetchLike, private readonly headers: Record<string, string>, private readonly timeoutMs?: number) {}

  private async call<T>(method: string, path: string, body?: unknown, query?: Record<string, string | undefined>): Promise<AuthResult<{ body: T; headers: Headers }>> {
    const { signal, cleanup } = makeSignal(undefined, this.timeoutMs)
    try {
      const res = await this.fetch(this.base + path + (query ? toQuery(query) : ''), {
        method,
        headers: { ...this.headers, apikey: this.key, Authorization: `Bearer ${this.key}`, ...(body !== undefined ? { 'Content-Type': 'application/json;charset=UTF-8' } : {}) },
        body: body === undefined ? undefined : JSON.stringify(body),
        signal,
      })
      const parsed = await readBody(res)
      if (!res.ok) return { data: null, error: toAuthError(res.status, parsed) }
      return { data: { body: parsed as T, headers: res.headers }, error: null }
    } catch (e) {
      return { data: null, error: new AuthError(`Failed to reach the auth service: ${messageOf(e)}`, 0, 'unexpected_failure') }
    } finally {
      cleanup()
    }
  }

  async listUsers(p: { page?: number; perPage?: number } = {}): Promise<AuthResult<{ users: User[]; aud: string; total: number | null }>> {
    const r = await this.call<{ users: User[]; aud: string }>('GET', '/admin/users', undefined, { page: p.page?.toString(), per_page: p.perPage?.toString() })
    if (r.error) return r
    const t = r.data.headers.get('x-total-count')
    return { data: { users: r.data.body.users ?? [], aud: r.data.body.aud, total: t ? Number(t) : null }, error: null }
  }
  async getUserById(id: string): Promise<AuthResult<{ user: User }>> {
    const r = await this.call<User>('GET', `/admin/users/${encodeURIComponent(id)}`)
    return r.error ? r : { data: { user: r.data.body }, error: null }
  }
  async createUser(a: { email?: string; phone?: string; password?: string; email_confirm?: boolean; phone_confirm?: boolean; user_metadata?: Record<string, unknown>; app_metadata?: Record<string, unknown>; ban_duration?: string }): Promise<AuthResult<{ user: User }>> {
    const r = await this.call<User>('POST', '/admin/users', a)
    return r.error ? r : { data: { user: r.data.body }, error: null }
  }
  async updateUserById(id: string, a: { email?: string; phone?: string; password?: string; email_confirm?: boolean; phone_confirm?: boolean; user_metadata?: Record<string, unknown>; app_metadata?: Record<string, unknown>; ban_duration?: string }): Promise<AuthResult<{ user: User }>> {
    const r = await this.call<User>('PUT', `/admin/users/${encodeURIComponent(id)}`, a)
    return r.error ? r : { data: { user: r.data.body }, error: null }
  }
  async deleteUser(id: string, shouldSoftDelete = false): Promise<AuthResult<null>> {
    const r = await this.call<unknown>('DELETE', `/admin/users/${encodeURIComponent(id)}`, { should_soft_delete: shouldSoftDelete })
    return r.error ? r : { data: null as never, error: null }
  }
  async inviteUserByEmail(email: string, o: { redirectTo?: string; data?: Record<string, unknown> } = {}): Promise<AuthResult<{ user: User }>> {
    const r = await this.call<User>('POST', '/invite', { email, data: o.data }, { redirect_to: o.redirectTo })
    return r.error ? r : { data: { user: r.data.body }, error: null }
  }
  async generateLink(p: { type: 'signup' | 'invite' | 'magiclink' | 'recovery' | 'email_change_current' | 'email_change_new'; email: string; password?: string; newEmail?: string; options?: { redirectTo?: string; data?: Record<string, unknown> } }): Promise<AuthResult<{ properties: { action_link: string; email_otp: string; hashed_token: string; redirect_to: string; verification_type: string }; user: User }>> {
    const r = await this.call<Record<string, unknown>>('POST', '/admin/generate_link', { type: p.type, email: p.email, password: p.password, new_email: p.newEmail, data: p.options?.data, redirect_to: p.options?.redirectTo })
    if (r.error) return r
    const { action_link, email_otp, hashed_token, redirect_to, verification_type, ...user } = r.data.body
    return { data: { properties: { action_link, email_otp, hashed_token, redirect_to, verification_type } as never, user: user as unknown as User }, error: null }
  }
}
