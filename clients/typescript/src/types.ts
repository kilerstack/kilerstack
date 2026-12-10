import type { AuthError, StorageError } from './errors.js'

export type Json = string | number | boolean | null | { [key: string]: Json | undefined } | Json[]

/** Result of a call: exactly one of `data` and `error` is set. */
export type Result<T, E = Error> = { data: T; error: null } | { data: null; error: E }
export type AuthResult<T> = Result<T, AuthError>
export type StorageResult<T> = Result<T, StorageError>

export interface UserIdentity {
  id: string
  user_id: string
  identity_data?: Record<string, unknown>
  provider: string
  created_at?: string
  last_sign_in_at?: string
  updated_at?: string
}

export interface Factor {
  id: string
  friendly_name?: string
  factor_type: 'totp' | 'phone' | string
  status: 'verified' | 'unverified' | string
  created_at?: string
  updated_at?: string
}

export interface User {
  id: string
  aud: string
  role?: string
  email?: string
  phone?: string
  email_confirmed_at?: string
  phone_confirmed_at?: string
  confirmed_at?: string
  last_sign_in_at?: string
  app_metadata: Record<string, unknown>
  user_metadata: Record<string, unknown>
  identities?: UserIdentity[]
  factors?: Factor[]
  is_anonymous?: boolean
  created_at: string
  updated_at?: string
  [key: string]: unknown
}

export interface Session {
  access_token: string
  refresh_token: string
  /** Lifetime in seconds, as the server sent it. */
  expires_in: number
  /** Unix time (seconds) when the access token expires. */
  expires_at?: number
  token_type: string
  user: User
}

export type AuthChangeEvent = 'INITIAL_SESSION' | 'SIGNED_IN' | 'SIGNED_OUT' | 'TOKEN_REFRESHED' | 'USER_UPDATED' | 'PASSWORD_RECOVERY'

/** Where the client keeps the session. `getItem` may return a promise. */
export interface SessionStorage {
  getItem(key: string): string | null | Promise<string | null>
  setItem(key: string, value: string): void | Promise<void>
  removeItem(key: string): void | Promise<void>
}

export interface AuthOptions {
  /** Refresh the access token before it expires. Default true. Set false in tests. */
  autoRefreshToken?: boolean
  /** Keep the session in `storage`. Default true. With false the session lives in memory only. */
  persistSession?: boolean
  /** Session storage. Default: `localStorage` in a browser, memory elsewhere. */
  storage?: SessionStorage
  /** Key inside `storage`. Default `kilerstack.auth.token`. */
  storageKey?: string
}

export interface RealtimeOptions {
  /** A WebSocket constructor. Needed on Node 20, where there is no global WebSocket. */
  transport?: new (url: string) => WebSocketLike
  /** Heartbeat period in ms. Default 25000. */
  heartbeatIntervalMs?: number
  /** Time to wait for a join reply in ms. Default 10000. */
  timeoutMs?: number
  /** Reconnect delays in ms. Default 1000, 2000, 5000, 10000. The last value repeats. */
  reconnectDelaysMs?: number[]
}

export interface ClientOptions {
  auth?: AuthOptions
  realtime?: RealtimeOptions
  /** Headers sent on every request. */
  headers?: Record<string, string>
  /** Default schema for REST calls. Default `public`. */
  db?: { schema?: string }
  /** A fetch implementation. Default: the global `fetch`. */
  fetch?: (input: string, init?: RequestInit) => Promise<Response>
  /** Abort a REST, storage or function request after this many ms. Default: no limit. */
  timeoutMs?: number
}

/** The part of the WebSocket API that the realtime client uses. */
export interface WebSocketLike {
  readyState: number
  send(data: string): void
  close(code?: number, reason?: string): void
  onopen: ((ev: unknown) => void) | null
  onclose: ((ev: { code?: number; reason?: string }) => void) | null
  onerror: ((ev: unknown) => void) | null
  onmessage: ((ev: { data: unknown }) => void) | null
}
