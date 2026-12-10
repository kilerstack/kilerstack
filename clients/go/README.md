# kilerstack Go client

A Go client for one [kilerstack](https://github.com/kilerstack/kilerstack) project: Auth, the Data API,
Storage, Edge Functions and Realtime. It follows the shape of `supabase-js`.

- Go 1.22 or newer. No dependency outside the standard library (the WebSocket client is built in).
- Every call takes a `context.Context`.
- Errors from the server are typed: `*kilerstack.APIError` and `*kilerstack.FunctionsError`.

> The Supabase client libraries (supabase-js, supabase-flutter, supabase-swift, supabase-py and others) work with
> kilerstack too. Use this library when you want a typed Go client with no extra dependency.

Documentation: <https://kilerstack.github.io/clients/go>

## Install

There is no release yet. Use the repository directly:

```sh
go get github.com/kilerstack/kilerstack/clients/go@main
```

```go
import ks "github.com/kilerstack/kilerstack/clients/go"
```

## Create a client

```go
c, err := ks.NewClient("https://myproject.base.example.com", anonKey)
if err != nil { log.Fatal(err) }
defer c.Close() // stops the token refresh timer and the Realtime socket
```

The URL is the project URL: `https://<host>/p/<ref>` (path mode) or `https://<ref>.<base-domain>` (host mode).
The key is the anon key in an app, or the service_role key on a server.

## Auth

```go
res, err := c.Auth.SignUp(ctx, ks.SignUpParams{Email: "me@example.com", Password: "a long password"})
res, err = c.Auth.SignInWithPassword(ctx, ks.Credentials{Email: "me@example.com", Password: "a long password"})
user, err := c.Auth.GetUser(ctx)
c.Auth.OnAuthStateChange(func(ev ks.AuthEvent, s *ks.Session) { log.Println(ev) })
err = c.Auth.SignOut(ctx, ks.ScopeLocal)
```

The client keeps the session, refreshes the token before it ends and uses it for every other call.

## Data API

```go
var todos []Todo
_, err := c.From("todos").Select("id, title, owner(name)").Eq("done", false).Order("id", ks.Desc()).Limit(20).Scan(ctx, &todos)

_, err = c.From("todos").Insert(map[string]any{"title": "write docs"}).Returning("*").Scan(ctx, &todos)
_, err = c.From("todos").Update(map[string]any{"done": true}).Eq("id", 1).Execute(ctx)

var n int
_, err = c.RPC("add_numbers", map[string]any{"a": 1, "b": 2}).Scan(ctx, &n)
```

## Storage

```go
files := c.Storage.From("avatars")
_, err := files.Upload(ctx, "me.png", file, &ks.FileOptions{ContentType: "image/png", Upsert: true})
url := files.PublicURL("me.png", &ks.PublicURLOptions{Transform: &ks.Transform{Width: 64, Height: 64}})
link, err := files.CreateSignedURL(ctx, "me.png", time.Hour, nil)
err = files.UploadResumable(ctx, "big.mp4", f, size, &ks.ResumableOptions{Progress: func(sent, total int64) {}})
```

## Functions

```go
res, err := c.Functions.Invoke(ctx, "hello", &ks.InvokeOptions{Body: map[string]any{"name": "Ann"}})
var out struct{ Message string }
err = res.JSON(&out)
```

## Realtime

```go
ch := c.Realtime.Channel("room-1", ks.WithPresenceKey("ann")).
    OnBroadcast("cursor", func(m ks.BroadcastMessage) { log.Println(m.Event, string(m.Payload)) }).
    OnPostgresChanges(ks.PostgresChangesFilter{Event: "*", Table: "todos"}, func(ch ks.PostgresChange) { log.Println(ch.EventType, ch.New) }).
    OnPresenceSync(func() { log.Println("who is here:", ch.PresenceState()) })
err := ch.Subscribe(ctx)
err = ch.Send(ctx, "cursor", map[string]any{"x": 1, "y": 2})
err = ch.Track(ctx, map[string]any{"name": "Ann"})
```

After a lost connection the client reconnects and rejoins by itself. Use `OnStatus` to follow it.

## Tests

```sh
go test -race ./...                    # unit tests with fake servers, no Docker
scripts/integration.sh                 # builds kilerstack, starts a real project, runs the integration tests
```

`scripts/integration.sh` needs Docker, Go, curl and python3. See the script header for its settings.

## What is not there

PKCE and SAML sign-in, WebAuthn, proxy settings for Realtime, binary Realtime frames, the Realtime HTTP broadcast
fallback, the Storage S3 protocol (kilerstack has none), and embedded resource helpers (write them in the select string).
Details are in the documentation.

## License

Apache 2.0.
