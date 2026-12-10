# Kilerstack for Swift

A Swift client for a [kilerstack](https://kilerstack.github.io) project: auth, REST, storage, functions and realtime.
It uses Foundation only. No other package is needed.

kilerstack speaks the Supabase API, so the Supabase Swift client also works with a kilerstack project.
Use this package when you want a small client with no dependencies and async/await in every call.

- Swift 5.9 or newer, with `async`/`await`. It builds in the Swift 6 language mode without warnings.
- iOS 15, macOS 12, tvOS 15, watchOS 8. Linux is supported by design but not tested yet.

## Install

Add the package in `Package.swift`:

```swift
.package(url: "https://github.com/kilerstack/kilerstack", from: "0.1.0"),
// The package lives in the folder clients/swift of that repository.
```

Or in Xcode: **File > Add Package Dependencies**. Until the package has its own repository, use a local path:

```swift
.package(path: "../kilerstack/clients/swift"),
```

Then add `Kilerstack` to the dependencies of your target.

## Quick start

```swift
import Kilerstack

let client = try KilerstackClient(url: "https://abc123.base.example.com", key: "<anon key>")

// Auth
try await client.auth.signUp(email: "ada@example.com", password: "a-long-password")
let session = try await client.auth.signIn(email: "ada@example.com", password: "a-long-password")

// REST
struct Todo: Codable { var id: Int?; var title: String; var done: Bool? }
try await client.from("todos").insert(Todo(title: "Buy milk")).execute()
let open = try await client.from("todos").select().eq("done", false).order("id").execute(as: [Todo].self)

// Storage
try await client.storage.from("avatars").upload("ada.png", data: pngData, options: FileOptions(upsert: true))
let url = try client.storage.from("avatars").publicURL("ada.png", transform: TransformOptions(width: 200, height: 200))

// Functions
let reply = try await client.functions.invoke("hello", body: .json(["name": "Ada"]))

// Realtime
let channel = client.realtime.channel("room-1")
let messages = channel.broadcasts(event: "ping")
try await channel.subscribe()
try await channel.send(event: "ping", payload: ["n": 1])
for await message in messages { print(message.payload); break }
```

The project URL is `https://<ref>.<base domain>` or, on a local server, `http://127.0.0.1:8000/p/<ref>`.
Use the `anon` key in an app. Never ship the `service_role` key.

The full guide, with a section for every module, is on the docs site: <https://kilerstack.github.io/clients/swift>.

## Test

```sh
swift test                                  # unit tests, no server needed
Scripts/integration-server.sh up            # starts a local server, prints `export` lines
eval "$(Scripts/integration-server.sh up)"  # export them, then:
swift test                                  # the integration tests run too
Scripts/integration-server.sh down
```

The integration tests skip themselves when `KILERSTACK_TEST_URL`, `KILERSTACK_TEST_ANON_KEY` and
`KILERSTACK_TEST_SERVICE_KEY` are not set.

## License

Apache 2.0. See `LICENSE`.
