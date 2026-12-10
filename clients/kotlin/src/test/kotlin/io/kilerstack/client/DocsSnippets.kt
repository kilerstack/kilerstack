package io.kilerstack.client

import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import java.io.ByteArrayInputStream
import java.io.File
import kotlin.time.Duration.Companion.seconds

@Serializable data class DTodo(val id: Long? = null, val title: String, val done: Boolean = false)
@Serializable data class DMessage(val id: Int, val body: String? = null)
@Serializable data class Greeting(val msg: String)

@Suppress("unused", "UNUSED_VARIABLE")
private suspend fun docs(url: String, key: String, bytes: ByteArray, redirectUrl: String, savedUrl: String) {
    val client = createKilerstackClient(url, key) {
        autoRefreshToken = true
        refreshMargin = 60.seconds
        requestTimeout = 30.seconds
        headers["x-app-version"] = "1.4.0"
        realtime { heartbeatInterval = 25.seconds; reconnectMax = 10.seconds }
    }
    val up = client.auth.signUpWith(email = "me@example.com", password = "a-long-password")
    val session = client.auth.signInWithPassword(email = "me@example.com", password = "a-long-password")
    client.auth.currentUser?.email
    client.auth.getUser()
    client.auth.updateUser(data = buildJsonObject { put("name", "Ada") })
    client.auth.signOut()
    val oauth = client.auth.oauthUrl("google", redirectTo = "myapp://auth")
    client.auth.signInWithRedirectUrl(redirectUrl)
    client.auth.events.collect { e ->
        when (e) {
            is AuthEvent.SignedIn -> println("in ${e.session.user?.id}")
            AuthEvent.SignedOut -> println("out")
            is AuthEvent.TokenRefreshed -> Unit
            is AuthEvent.UserUpdated -> Unit
        }
    }
    val enrollment = client.auth.mfa.enroll(friendlyName = "phone")
    client.auth.mfa.challengeAndVerify(enrollment.id, "123456")
    client.auth.mfa.getAuthenticatorAssuranceLevel()
    client.auth.mfa.unenroll(enrollment.id)
    val admin = createKilerstackClient(url, key)
    val user = admin.auth.admin.createUser(AdminUserAttributes(email = "a@b.c", password = "x", emailConfirm = true))
    admin.auth.admin.listUsers(page = 1, perPage = 50)
    admin.auth.admin.updateUserById(user.id, AdminUserAttributes(userMetadata = buildJsonObject { put("k", "v") }))
    admin.auth.admin.generateLink(LinkType.Magiclink, "a@b.c")
    admin.auth.admin.deleteUser(user.id)

    val open = client.from("todos").select().eq("done", false).order("id").limit(20).decodeList<DTodo>()
    val one = client.from("todos").select().eq("id", 1).decodeSingle<DTodo>()
    val maybe = client.from("todos").select().eq("id", 1).decodeSingleOrNull<DTodo>()
    client.from("todos").insert(DTodo(title = "write docs")).execute()
    val saved = client.from("todos").insert(DTodo(title = "x")).select().decodeSingle<DTodo>()
    client.from("todos").update(buildJsonObject { put("done", true) }).eq("id", 1).execute()
    client.from("todos").upsert(DTodo(id = 1, title = "x"), onConflict = "id").execute()
    client.from("todos").delete().eq("id", 1).execute()
    val sum = client.rpc("add_numbers", buildJsonObject { put("a", 2); put("b", 3) }).decodeAs<Int>()
    client.from("todos").select(count = Count.Exact).execute().count
    client.schema("app").from("t").select().execute()
    client.rpc("fn", buildJsonObject { }, get = true).execute()
    client.from("todos").select().csv().execute().body

    val files = client.storage.from("avatars")
    files.upload("ada/face.png", bytes, UploadOptions(contentType = "image/png", upsert = true))
    files.upload("ada/big.mp4", File("big.mp4"))
    files.upload("ada/log.txt", length = 5L) { ByteArrayInputStream(bytes) }
    files.download("ada/face.png")
    files.downloadTo("ada/face.png", File("face.png"))
    files.list("ada", ListOptions(limit = 20, sortBy = "name"))
    files.move("ada/face.png", "ada/old.png")
    files.copy("ada/old.png", "backup/old.png")
    files.remove(listOf("ada/old.png"))
    files.exists("ada/face.png")
    client.storage.createBucket("avatars", public = true, fileSizeLimit = 5_000_000, allowedMimeTypes = listOf("image/png"))
    client.storage.listBuckets()
    client.storage.updateBucket("avatars", public = false)
    client.storage.emptyBucket("avatars")
    client.storage.deleteBucket("avatars")
    files.publicUrl("ada/face.png")
    files.createSignedUrl("ada/face.png", expiresInSeconds = 3600)
    files.createSignedUrls(listOf("a.png", "b.png"), 3600)
    val upl = files.createSignedUploadUrl("ada/new.png")
    client.storage.from("avatars").uploadToSignedUrl("ada/new.png", upl.token, bytes)
    val t = ImageTransform(width = 200, height = 200, resize = ResizeMode.Cover, quality = 70)
    files.publicUrl("ada/face.png", transform = t)
    files.createSignedUrl("ada/face.png", 3600, transform = t)
    files.download("ada/face.png", transform = t)
    val result = files.uploadResumable("videos/big.mp4", File("big.mp4"), chunkSize = 6 * 1024 * 1024) { sent, total -> println("$sent / $total") }
    files.uploadResumable("videos/big.mp4", File("big.mp4"), resumeUrl = savedUrl)

    val reply = client.functions.invoke("hello", buildJsonObject { put("name", "Ada") })
    reply.status
    reply.text
    reply.decode<Greeting>()
    client.functions.invokeJson("hello", Greeting("x"))

    val channel = client.realtime.channel("room") {
        receiveOwnBroadcasts = true
        acknowledgeBroadcasts = true
        presenceKey = "ada"
    }
    val inserts = channel.postgresChanges(PostgresEvent.Insert, schema = "public", table = "messages", filter = "room_id=eq.7")
    val pings = channel.broadcastFlow("ping")
    val presence = channel.presenceChanges()
    kotlinx.coroutines.coroutineScope {
        val job = launch(start = CoroutineStart.UNDISPATCHED) { inserts.collect { println(it.decodeRecord<DMessage>()) } }
        channel.subscribe()
        channel.broadcast("ping", buildJsonObject { put("n", 1) })
        channel.track(buildJsonObject { put("name", "Ada") })
        channel.presenceState()
        channel.untrack()
        client.realtime.removeChannel(channel)
        job.cancel()
    }
    try {
        client.from("todos").insert(DTodo(title = "x")).execute()
    } catch (e: PostgrestException) {
        if (e.code == "42501") println("RLS")
    }
    client.close()
}

/** The snippets of docs/clients/kotlin.md must compile. This class is the guard: it never runs them. */
class DocsSnippetsTest { @org.junit.jupiter.api.Test fun `the snippets of the guide compile`() = runBlocking<Unit> { } }
