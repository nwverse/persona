package persona.linkprobe

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okio.ByteString
import okio.ByteString.Companion.encodeUtf8
import java.io.IOException
import kotlin.random.Random

/** Where the credential is kept; the app encrypts it (CredentialStore). */
interface LinkStore {
    fun load(): LinkConfig?
    fun save(config: LinkConfig)
    fun clear()
}

sealed interface LinkState {
    data object Connecting : LinkState
    /** The manager spoke on the link. [pending]: the user has not confirmed this device on the hub yet. */
    data class Connected(val hubName: String, val pending: Boolean) : LinkState
    data class Waiting(val reason: String, val delayMillis: Long) : LinkState
    /** The hub revoked the credential; it is deleted here and nothing reconnects. */
    data object Revoked : LinkState
}

/** Doubles from a second to a minute, with up to half taken off at random (server/internal/link/client.go backoff). */
class Backoff(private val random: Random = Random) {
    private var step = 0

    fun next(): Long {
        val full = minOf(1_000L shl step, 60_000L)
        if (full < 60_000L) step++
        return full / 2 + random.nextLong(full / 2 + 1)
    }

    fun reset() { step = 0 }
}

/** The active side of Persona Link (docs/operations/link.md "Link (active mode)") with [node] behind it. */
class LinkClient(
    private val store: LinkStore,
    private val node: NodeResponder,
    private val version: String,
    private val now: () -> Long,
    private val onState: (LinkState) -> Unit,
) {
    private val nudges = Channel<Unit>(Channel.CONFLATED)
    private val backoff = Backoff()

    /** The network changed: drop the socket, or the wait, and dial again now. */
    fun redial() { val _ = nudges.trySend(Unit) }

    /** Keeps the link until it is revoked (returns) or the caller cancels. */
    suspend fun run() {
        while (true) {
            val config = store.load() ?: return onState(LinkState.Revoked)
            onState(LinkState.Connecting)
            val end = dialAll(config)
            if (end.revoked) {
                store.clear()
                return onState(LinkState.Revoked)
            }
            if (end.connectedMillis >= 60_000 || end.code == GOING_AWAY || end.code == REDIAL) backoff.reset()
            val delay = when (end.code) {
                REDIAL -> 0
                GOING_AWAY -> Random.nextLong(251)
                REPLACED -> 30_000
                FORBIDDEN -> 300_000
                else -> backoff.next()
            }
            onState(LinkState.Waiting(end.reason, delay))
            val _ = withTimeoutOrNull(delay) { nudges.receive() }
        }
    }

    private class End(val code: Int, val reason: String, val connectedMillis: Long = 0, val revoked: Boolean = false)

    private sealed interface Signal {
        class Text(val text: String) : Signal
        class Ended(val end: End) : Signal
        data object Redial : Signal
    }

    private suspend fun dialAll(config: LinkConfig): End {
        val client = hubClient(config.pins)
        try {
            var last = End(0, "no address")
            for (endpoint in config.endpoints) {
                last = serve(client, config, endpoint)
                // Only an address that never answered makes the next one worth trying.
                if (last.revoked || last.code != 0 || last.connectedMillis > 0) return last
            }
            return last
        } finally {
            client.dispatcher.cancelAll()
            client.connectionPool.evictAll()
            client.dispatcher.executorService.shutdown()
        }
    }

    private suspend fun serve(client: OkHttpClient, config: LinkConfig, endpoint: String): End {
        val signals = Channel<Signal>(Channel.UNLIMITED)
        val socket = client.newWebSocket(request(config, endpoint + PATH), object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                val _ = webSocket.send(buildJsonObject {
                    put("type", "hello"); put("machine", config.machine); put("version", version); put("address", endpoint)
                }.toString())
            }
            override fun onMessage(webSocket: WebSocket, text: String) { val _ = signals.trySend(Signal.Text(text)) }
            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                val _ = webSocket.close(1000, null)
                val _ = signals.trySend(Signal.Ended(End(code, "closed by the hub ($code)", revoked = code == REVOKED)))
            }
            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                val _ = signals.trySend(Signal.Ended(refusal(response) ?: End(0, t.javaClass.simpleName)))
            }
        })
        var stream: WebSocket? = null
        var current = config
        var since = 0L
        try {
            while (true) {
                // The hub can accept the socket before the manager is there: connected is its first message, not the 101.
                val signal = if (since == 0L) withTimeoutOrNull(READY_MILLIS) { signals.receive() } ?: return End(0, "no answer")
                else next(signals)
                when (signal) {
                    is Signal.Redial -> return End(REDIAL, "network changed", now() - since)
                    is Signal.Ended -> return signal.end.run { End(code, reason, if (since == 0L) 0 else now() - since, revoked) }
                    is Signal.Text -> {
                        val message = runCatching { Json.parseToJsonElement(signal.text) as? JsonObject }.getOrNull() ?: continue
                        when (message.text("type")) {
                            "endpoints" -> {
                                if (since == 0L) since = maxOf(now(), 1)
                                current = updated(current, endpoint, message)
                                store.save(current)
                                onState(LinkState.Connected(current.hubName,
                                    (message["pending"] as? JsonPrimitive)?.booleanOrNull == true))
                            }
                            "open" -> {
                                val id = message.text("id")
                                if (!STREAM_ID.matches(id)) continue
                                stream?.cancel() // the manager keeps one node connection; a new one takes its place
                                stream = openStream(client, current, endpoint, id, socket)
                            }
                        }
                    }
                }
            }
        } finally {
            stream?.cancel()
            socket.cancel()
        }
    }

    private suspend fun next(signals: Channel<Signal>): Signal = kotlinx.coroutines.selects.select {
        signals.onReceive { it }
        nudges.onReceive { Signal.Redial }
    }

    private fun openStream(client: OkHttpClient, config: LinkConfig, endpoint: String, id: String, control: WebSocket): WebSocket =
        client.newWebSocket(request(config, "$endpoint$PATH/stream?id=$id"), object : WebSocketListener() {
            private lateinit var socket: WebSocket
            private val lines = LineBuffer { line -> node.answer(line)?.let { val _ = socket.send("$it\n".encodeUtf8()) } }
            override fun onOpen(webSocket: WebSocket, response: Response) { socket = webSocket }
            override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
                if (!lines.accept(bytes.toByteArray())) webSocket.cancel()
            }
            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) { val _ = webSocket.close(1000, null) }
            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                if (!::socket.isInitialized) {
                    val _ = control.send(buildJsonObject {
                        put("type", "open_failed"); put("id", id); put("error", "stream could not be opened")
                    }.toString())
                }
            }
        })

    /** The hub's own list replaces the saved addresses; the one that works stays first. */
    private fun updated(config: LinkConfig, endpoint: String, message: JsonObject): LinkConfig {
        val told = (message["endpoints"] as? JsonArray).orEmpty().mapNotNull { (it as? JsonObject)?.text("url")?.trimEnd('/') }
            .filter { it.startsWith("https://") }
        // Only a pinned pairing follows the hub's key rotation: one checked against the CAs stays that way.
        val pins = listOf(message.text("fp"), message.text("fp_next")).filter { it.isNotEmpty() }
        return config.copy(endpoints = (listOf(endpoint) + told.ifEmpty { config.endpoints }).distinct(),
            pins = if (config.pins.isEmpty() || message.text("fp").isEmpty()) config.pins else pins,
            hubName = message.text("hub_name").ifEmpty { config.hubName })
    }

    companion object {
        private const val PATH = "/api/v1/link"
        private const val READY_MILLIS = 10_000L
        private const val GOING_AWAY = 1001
        private const val REPLACED = 4001
        private const val REVOKED = 4002
        private const val FORBIDDEN = 403
        private const val REDIAL = -1
        private val STREAM_ID = Regex("[A-Za-z0-9_-]{1,64}")

        private fun request(config: LinkConfig, url: String) =
            Request.Builder().url(url).header("Authorization", "Bearer ${config.token}").build()

        /** What a refused upgrade means; null when the hub was not reached or may answer later. */
        private fun refusal(response: Response?): End? = when (response?.code) {
            401 -> End(401, "credential refused", revoked = true)
            403 -> {
                val body = runCatching { Json.parseToJsonElement(response.peekBody(4096).string()) as? JsonObject }.getOrNull()
                End(FORBIDDEN, "refused (403)", revoked = body?.text("code") == "machine_revoked")
            }
            null -> null
            else -> End(response.code, "HTTP ${response.code}")
        }

        /** Trades the one-time [link] for this device's own credential and saves it. */
        suspend fun pair(link: PairLink, systemName: String, store: LinkStore): LinkConfig = withContext(Dispatchers.IO) {
            val client = hubClient(link.pins)
            val body = buildJsonObject {
                put("kind", "link"); put("machine", link.machine); put("name", systemName); put("system_name", systemName)
            }.toString().toRequestBody("application/json".toMediaType())
            var failure = IOException("no address")
            for (endpoint in link.endpoints) {
                val response = try {
                    client.newCall(Request.Builder().url("$endpoint/api/v1/auth/tokens")
                        .header("Authorization", "Bearer ${link.code}").post(body).build()).execute()
                } catch (e: IOException) {
                    failure = e
                    continue
                }
                response.use {
                    // The hub answered: the code works once, so no other address is asked.
                    if (!it.isSuccessful) throw IOException("HTTP ${it.code}")
                    val reply = Json.parseToJsonElement(it.body!!.string()) as JsonObject
                    if (reply.text("role") != "link" || reply.text("token").isEmpty()) throw IOException("not a link credential")
                    val config = LinkConfig(link.machine, reply.text("token"), (listOf(endpoint) + link.endpoints).distinct(), link.pins)
                    store.save(config)
                    return@withContext config
                }
            }
            throw failure
        }
    }
}
