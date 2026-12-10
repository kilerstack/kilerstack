# kilerstack client for Kotlin

A Kotlin client for [kilerstack](https://kilerstack.github.io) projects: auth, REST, storage, functions and realtime.
It runs on the JVM 17. It uses no Android API, so it fits an Android app, but kilerstack has not tested it on a device yet.

> The supabase clients (supabase-js, supabase-kt, and others) work with kilerstack too. Use this library when you want
> a small client that follows what kilerstack does, with typed errors and coroutines.

Full guide: <https://kilerstack.github.io/clients/kotlin>

## Install

The library is not on Maven Central yet. Build it from source:

```sh
./gradlew publishToMavenLocal      # in clients/kotlin
```

```kotlin
// build.gradle.kts of your app
repositories { mavenLocal(); mavenCentral() }
dependencies { implementation("io.kilerstack:client:0.1.0") }
plugins { kotlin("plugin.serialization") }   // for your own @Serializable classes
```

## Quickstart

```kotlin
val client = createKilerstackClient("http://127.0.0.1:8000/p/<ref>", "<anon key>")

client.auth.signInWithPassword(email = "me@example.com", password = "a-long-password")

@Serializable data class Todo(val id: Long? = null, val title: String, val done: Boolean = false)
client.from("todos").insert(Todo(title = "write docs")).execute()
val todos = client.from("todos").select().eq("done", false).order("id").decodeList<Todo>()

client.storage.from("avatars").upload("me.png", bytes, UploadOptions(contentType = "image/png"))
val reply = client.functions.invoke("hello", buildJsonObject { put("name", "Ada") })

val channel = client.realtime.channel("room")
val inserts = channel.postgresChanges(PostgresEvent.Insert, table = "todos")
launch(start = CoroutineStart.UNDISPATCHED) { inserts.collect { println(it.record) } }
channel.subscribe()

client.close()
```

## Dependencies

| Library | Why |
|---|---|
| OkHttp 4.12 | HTTP and WebSocket. It runs on the JVM and on Android, supports HTTP/2, and cancels calls with coroutines. |
| kotlinx.serialization 1.9 | JSON with compile-time serializers. No reflection. Works with R8. |
| kotlinx.coroutines 1.10 | `suspend` functions, `Flow`, cancellation and timeouts. |

## Build and test

```sh
./gradlew build            # compile, unit tests, jars
scripts/it.sh              # integration tests against a real server (Docker, Go, a kilerstack checkout)
```

## Status

Version 0.1.0. The API can change before 1.0. JVM and Android only: the code keeps platform parts (OkHttp) in
`internal` classes, so a Kotlin Multiplatform port is possible, but there is none yet.

License: Apache-2.0.
