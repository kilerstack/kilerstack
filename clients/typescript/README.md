# @kilerstack/client

A TypeScript client for [kilerstack](https://github.com/kilerstack/kilerstack) projects.
It covers Auth, REST, Storage, Edge Functions and Realtime.
It has no runtime dependencies. It uses `fetch` and `WebSocket`.

kilerstack speaks the Supabase protocols, so `@supabase/supabase-js` also works with a kilerstack project.
Use this package when you want a small client that is tested against kilerstack itself.

## Install

```sh
npm install @kilerstack/client
```

Needs Node 20 or later, or a current browser. ESM and CommonJS builds are included.
Node 20 has no global `WebSocket`. Pass one with `realtime: { transport }` (see [Realtime](#realtime)).

## Create a client

```ts
import { createClient } from '@kilerstack/client'

const ks = createClient('https://<ref>.base.example.com', '<anon key>')
// Path mode works too: createClient('http://127.0.0.1:8000/p/<ref>', '<anon key>')
```

Use the anon key in apps. Use the service_role key only on your own servers.
Find both in the panel (**Settings > API Keys**) or with `kilerstack project keys <ref>`.

Every call returns `{ data, error }`. Nothing throws unless you ask (`.throwOnError()` on REST calls).

```ts
const { data, error } = await ks.from('todos').select()
if (error) console.error(error.code, error.message)
```

Options:

| Option | Default | Meaning |
|---|---|---|
| `auth.autoRefreshToken` | `true` | Refresh the access token before it expires. |
| `auth.persistSession` | `true` | Keep the session in `auth.storage`. |
| `auth.storage` | `localStorage` in a browser, memory elsewhere | Any `{ getItem, setItem, removeItem }`. |
| `auth.storageKey` | `kilerstack.auth.token` | Key inside the storage. |
| `db.schema` | `public` | Schema for REST calls. |
| `headers` | none | Extra headers on every request. |
| `fetch` | global `fetch` | Your own fetch. |
| `timeoutMs` | none | Abort a request after this time. |
| `realtime.transport` | global `WebSocket` | A WebSocket class. |
| `realtime.heartbeatIntervalMs` | `25000` | Heartbeat period. |
| `realtime.timeoutMs` | `10000` | Join reply timeout. |
| `realtime.reconnectDelaysMs` | `[1000, 2000, 5000, 10000]` | Delays before each reconnect. The last value repeats. |

Call `await ks.close()` when you are done. It stops timers and closes the socket.

## Auth

```ts
await ks.auth.signUp({ email, password, options: { data: { name: 'Ada' } } })
await ks.auth.signInWithPassword({ email, password })
await ks.auth.signInWithOtp({ email })                       // magic link or code
await ks.auth.verifyOtp({ email, token: '123456', type: 'email' })
const { data } = ks.auth.signInWithOAuth({ provider: 'google', options: { redirectTo } })  // open data.url
await ks.auth.setSessionFromUrl(window.location.href)       // after the redirect
await ks.auth.signInAnonymously()
await ks.auth.updateUser({ data: { theme: 'dark' } })
await ks.auth.resetPasswordForEmail(email, { redirectTo })
const { data: { session } } = await ks.auth.getSession()
await ks.auth.signOut()

const { data: { subscription } } = ks.auth.onAuthStateChange((event, session) => {
  // INITIAL_SESSION, SIGNED_IN, SIGNED_OUT, TOKEN_REFRESHED, USER_UPDATED
})
subscription.unsubscribe()
```

Multi-factor (TOTP):

```ts
const { data } = await ks.auth.mfa.enroll({ factorType: 'totp' })     // data.totp.qr_code, data.totp.secret
await ks.auth.mfa.challengeAndVerify({ factorId: data.id, code })     // the session becomes aal2
```

Admin calls need the service_role key:

```ts
const admin = createClient(url, serviceKey, { auth: { persistSession: false } })
await admin.auth.admin.createUser({ email, password, email_confirm: true })
await admin.auth.admin.listUsers({ page: 1, perPage: 50 })
await admin.auth.admin.generateLink({ type: 'magiclink', email })
await admin.auth.admin.deleteUser(id)
```

Session storage: pass any object with `getItem`, `setItem` and `removeItem` (sync or async), for example a wrapper for React Native `AsyncStorage` or Expo `SecureStore`.

## REST

```ts
await ks.from('todos').insert({ title: 'Write docs' })
await ks.from('todos').insert([{ title: 'a' }, { title: 'b' }]).select()        // return the rows
await ks.from('todos').upsert({ id: 1, title: 'x' }, { onConflict: 'id' })
await ks.from('todos').update({ done: true }).eq('id', 1)
await ks.from('todos').delete().eq('id', 1)

const { data, count } = await ks
  .from('todos')
  .select('id, title, owner:profiles(name)', { count: 'exact' })
  .eq('done', false)
  .ilike('title', '%docs%')
  .order('id', { ascending: false })
  .range(0, 9)

await ks.from('todos').select().eq('id', 1).single()          // exactly one row
await ks.from('todos').select().eq('id', 1).maybeSingle()     // one row or null
await ks.from('todos').select().csv()                         // text
await ks.rpc('add', { a: 1, b: 2 })                           // POST
await ks.rpc('add', { a: 1, b: 2 }, { get: true })            // GET, for stable functions
await ks.schema('private').from('things').select()
```

Filters: `eq neq gt gte lt lte like ilike is in contains containedBy overlaps rangeGt rangeGte rangeLt rangeLte rangeAdjacent textSearch not or match filter`.
Modifiers: `order limit range single maybeSingle csv returns abortSignal throwOnError`.

Type a table with a row type: `ks.from<Todo>('todos')`.

## Storage

```ts
await ks.storage.createBucket('photos', { public: false, fileSizeLimit: '5MB', allowedMimeTypes: ['image/png'] })
const photos = ks.storage.from('photos')

await photos.upload('me/a.png', file, { contentType: 'image/png', upsert: true })
const { data: blob } = await photos.download('me/a.png', { transform: { width: 200 } })
await photos.list('me', { limit: 20, sortBy: { column: 'name', order: 'asc' } })
await photos.move('me/a.png', 'me/b.png')
await photos.copy('me/b.png', 'me/c.png')
await photos.remove(['me/b.png'])

photos.getPublicUrl('me/a.png', { transform: { width: 100, height: 100, resize: 'cover' } }).data.publicUrl
await photos.createSignedUrl('me/a.png', 60)                  // 60 seconds
await photos.createSignedUrls(['me/a.png', 'me/c.png'], 60)

const { data: up } = await photos.createSignedUploadUrl('me/new.png')   // give up.token to a client without a session
await ks.storage.from('photos').uploadToSignedUrl('me/new.png', up.token, file)

await photos.resumableUpload('videos/big.mp4', bigFile, { chunkSize: 6 * 1024 * 1024, onProgress: (sent, total) => {} })
```

Image transforms keep the source format. `format` accepts only `'origin'`.
`resumableUpload` uses the TUS 1.0.0 protocol and retries a failed chunk from the offset the server reports.

## Edge Functions

```ts
const { data, error } = await ks.functions.invoke('hello', { body: { name: 'Ada' } })
```

JSON, text and binary answers are parsed by content type.
A status outside 200-299 gives a `FunctionsHttpError` (the `Response` is in `error.context`).
A gateway failure gives `FunctionsRelayError`. A network failure gives `FunctionsFetchError`.

## Realtime

```ts
const room = ks.channel('room-1', { broadcast: { self: true, ack: true }, presence: { key: 'ada' } })
  .on('broadcast', { event: 'cursor' }, ({ payload }) => console.log(payload))
  .on('presence', { event: 'sync' }, () => console.log(room.presenceState()))
  .on('postgres_changes', { event: '*', schema: 'public', table: 'todos' }, (p) => console.log(p.eventType, p.new, p.old))
  .subscribe(async (status) => {
    if (status === 'SUBSCRIBED') {
      await room.send({ type: 'broadcast', event: 'cursor', payload: { x: 1, y: 2 } })
      await room.track({ name: 'Ada' })
    }
  })

await ks.removeChannel(room)
```

- Add `postgres_changes` listeners before `subscribe()`. The table must be in the `supabase_realtime` publication.
- A private channel (`{ private: true }`) checks the policies on `realtime.messages`. Sign in first.
- The client sends the session token to Realtime and renews it after each refresh.
- A dropped connection reconnects with a delay and the channels join again.
- On Node 20, install `ws` and pass it: `createClient(url, key, { realtime: { transport: WebSocket as never } })`.

## Errors

| Class | Where | Fields |
|---|---|---|
| `AuthError` | Auth | `message`, `status`, `code` (for example `invalid_credentials`) |
| `PostgrestError` | REST | `message`, `details`, `hint`, `code` (for example `PGRST116`, `42501`) |
| `StorageError` | Storage | `message`, `status`, `code` |
| `FunctionsHttpError`, `FunctionsRelayError`, `FunctionsFetchError` | Functions | `status`, `context` |

## Tests

```sh
npm install
npm test                      # unit tests, no server needed
```

Integration tests need a running kilerstack server:

```sh
export KS_ORIGIN=http://127.0.0.1:8000        # default http://127.0.0.1:57000
export KS_ADMIN_PASSWORD=...                  # admin password of that server
export KS_BIN=/path/to/kilerstack             # needed only for the Edge Function tests
npm run test:integration
```

Each file creates its own project and deletes it at the end.

## Not implemented

- Realtime broadcast with binary payloads (the client speaks protocol 1.0.0, JSON frames).
- `getClaims`, passkeys, SAML, and `reauthenticate`.
- Typed query results from a database schema (use `from<Row>()` or `.returns<T>()`).
- Browser redirect handling for OAuth. `signInWithOAuth` returns the URL. You open it.

## License

Apache-2.0.
