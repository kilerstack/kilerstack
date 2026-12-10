package io.kilerstack.client

import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject

public enum class SocketStatus { Disconnected, Connecting, Connected }

public enum class ChannelStatus { Unsubscribed, Subscribing, Subscribed, Unsubscribing }

/** Which row changes a [RealtimeChannel.postgresChanges] binding listens to. */
public enum class PostgresEvent(internal val wire: String) {
    Insert("INSERT"),
    Update("UPDATE"),
    Delete("DELETE"),
    All("*"),
}

/** One row change of the database. [oldRecord] has the key columns only, unless the table uses `REPLICA IDENTITY FULL`. */
public data class PostgresChange(
    /** `INSERT`, `UPDATE` or `DELETE`. */
    val type: String,
    val schema: String,
    val table: String,
    val commitTimestamp: String?,
    val record: JsonObject,
    val oldRecord: JsonObject,
    val columns: List<JsonObject>,
    val errors: JsonElement?,
)

public data class BroadcastMessage(val event: String, val payload: JsonElement)

/** Who joined and who left. Each key maps to the metas (the objects the users tracked). */
public data class PresenceChange(
    val joins: Map<String, List<JsonObject>>,
    val leaves: Map<String, List<JsonObject>>,
)

/** Settings of one channel. Set them in the block of [Realtime.channel]. */
public class ChannelConfig {
    /** Receive the broadcasts you send yourself. */
    public var receiveOwnBroadcasts: Boolean = false

    /** Wait for the server to confirm each [RealtimeChannel.broadcast]. */
    public var acknowledgeBroadcasts: Boolean = false

    /** The key that groups your presence entries. The server makes one when it is empty. */
    public var presenceKey: String = ""

    /** Turn presence on. It is on already when you call [RealtimeChannel.presenceChanges] or set a [presenceKey]. */
    public var enablePresence: Boolean = false

    /** A private channel checks the policies on `realtime.messages`. */
    public var private: Boolean = false
}
