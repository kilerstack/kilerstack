/** Error shapes returned by the client. Calls return `{ data, error }`; they do not throw unless you ask. */

export class KilerstackError extends Error {
  constructor(message: string, readonly status?: number, readonly code?: string) {
    super(message)
    this.name = new.target.name
  }
}

/** Auth service error (GoTrue). */
export class AuthError extends KilerstackError {
  constructor(message: string, status?: number, code?: string) {
    super(message, status, code)
  }
}

/** Storage service error. `code` carries the service error name when the server sends one. */
export class StorageError extends KilerstackError {}

/** Error from PostgREST. Fields follow the service answer. */
export class PostgrestError extends Error {
  details: string | null
  hint: string | null
  code: string
  constructor(init: { message: string; details?: string | null; hint?: string | null; code?: string }) {
    super(init.message)
    this.name = 'PostgrestError'
    this.details = init.details ?? null
    this.hint = init.hint ?? null
    this.code = init.code ?? ''
  }
}

/** The function answered with a status outside 200-299. `context` is the raw Response. */
export class FunctionsHttpError extends KilerstackError {
  constructor(readonly context: Response) {
    super('Edge Function returned a non-2xx status code', context.status)
  }
}
/** The gateway could not reach the function (header `x-relay-error`). */
export class FunctionsRelayError extends KilerstackError {
  constructor(readonly context: Response) {
    super('Relay error invoking the Edge Function', context.status)
  }
}
/** The request did not reach the server (network down, abort, timeout). */
export class FunctionsFetchError extends KilerstackError {
  constructor(readonly context: unknown) {
    super('Failed to send a request to the Edge Function')
  }
}

export function isAbortError(e: unknown): boolean {
  return typeof e === 'object' && e !== null && (e as { name?: string }).name === 'AbortError'
}

export function messageOf(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}
