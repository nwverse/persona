package persona.spacepro.remote

import io.ktor.http.ContentType
import io.ktor.http.HttpMethod
import io.ktor.http.HttpStatusCode
import io.ktor.http.content.OutgoingContent
import io.ktor.server.application.ApplicationCall
import io.ktor.server.application.ApplicationCallPipeline
import io.ktor.server.application.call
import io.ktor.server.application.install
import io.ktor.server.cio.CIO
import io.ktor.server.engine.embeddedServer
import io.ktor.server.request.contentLength
import io.ktor.server.request.httpMethod
import io.ktor.server.request.receiveChannel
import io.ktor.server.request.uri
import io.ktor.server.response.respond
import io.ktor.server.response.respondOutputStream
import io.ktor.server.response.respondText
import io.ktor.server.routing.route
import io.ktor.server.routing.routing
import io.ktor.server.websocket.DefaultWebSocketServerSession
import io.ktor.server.websocket.WebSockets
import io.ktor.server.websocket.webSocket
import io.ktor.utils.io.jvm.javaio.toInputStream
import io.ktor.websocket.CloseReason
import io.ktor.websocket.Frame
import io.ktor.websocket.close
import io.ktor.websocket.readText
import java.io.InputStream
import java.net.URI
import java.net.URLDecoder
import java.security.MessageDigest
import java.security.SecureRandom
import java.util.Base64
import java.util.UUID
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import javax.net.SocketFactory
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaTypeOrNull
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okio.BufferedSink
import okio.ByteString
import okio.ByteString.Companion.toByteString
import okio.source
import persona.core.contracts.ProtocolCompatibility
import persona.core.hub.HubHttpClient
import persona.core.hub.awaitResponse
import persona.core.hub.hubPath
import persona.core.hub.hubResolve
import persona.core.hub.hubUrl
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.state.HubWebAccess

fun interface HubWebAssets {
    /** Decoded absolute path at the root of the packaged site. */
    fun open(path: String): HubWebAsset?
}

class HubWebAsset(val contentType: String, val length: Long?, val stream: InputStream)

/** Only the official composer's unsent drafts may leave this ephemeral browser origin, into its local pairing partition. */
interface HubWebDrafts {
    fun snapshot(): String
    fun applyChange(body: String)
    companion object { const val MAX_BODY_BYTES = 2 * 1024 * 1024 }
}

/** One WebView's local origin. Only native code ever handles the paired hub's device credential. */
class HubWebGateway private constructor(
    private val access: HubWebAccess,
    private val assets: HubWebAssets,
    private val base: HttpUrl,
    private val transport: HubHttpClient,
    private val drafts: HubWebDrafts?,
) : AutoCloseable {
    private class WebHeaders(val client: String, val language: String?)

    // The native transport's default identifies an Android API client. The hub associates Web approvals with
    // the WebSocket client_hello's platform/version and tab instance, so preserve the actual web client's identity.
    private val http = transport.client.newBuilder()
        .readTimeout(0, TimeUnit.MILLISECONDS)
        .addInterceptor { chain ->
            val request = chain.request()
            val web = requireNotNull(request.tag(WebHeaders::class.java))
            val next = request.newBuilder()
            ProtocolCompatibility.clientHeaders.forEach { next.header(it, web.client) }
            web.language?.let { next.header("Accept-Language", it) }
            chain.proceed(next.build())
        }.build()
    private val host = "p-${UUID.randomUUID().toString().replace("-", "")}.persona.localhost"
    private val session = Base64.getUrlEncoder().withoutPadding().encodeToString(ByteArray(32).also(SecureRandom()::nextBytes))
    private val closed = AtomicBoolean()
    private val revoked = AtomicBoolean()
    @Volatile private var authority = ""
    val origin: String get() = "http://$authority"
    // Ports do not isolate cookies. Every window gets its own hostname and a host-only, session-only cookie.
    val cookie: String get() = "$COOKIE=$session; Path=/; HttpOnly; SameSite=Strict"

    private val server = embeddedServer(CIO, host = "127.0.0.1", port = 0, watchPaths = emptyList()) {
        install(WebSockets) { maxFrameSize = 16L * 1024 * 1024 }
        intercept(ApplicationCallPipeline.Plugins) {
            val rejection = reject(call)
            if (rejection != null) {
                call.respond(rejection)
                finish()
            }
        }
        routing {
            webSocket("/{path...}") {
                val url = target(call) ?: return@webSocket close(CloseReason(1008, "Unknown route"))
                relaySocket(this, upstream(call, url).build())
            }
            route("/{path...}") {
                handle {
                    val path = decodedPath(call.request.uri)
                    if (path == null) {
                        call.respond(HttpStatusCode.BadRequest)
                    } else if (path == "/__workspace/drafts") {
                        serveDrafts(call)
                    } else if (isHubPath(path)) {
                        val url = target(call)
                        if (url == null) call.respond(HttpStatusCode.BadRequest) else relayHttp(call, url)
                    } else {
                        serveAsset(call, path)
                    }
                }
            }
        }
    }

    private fun reject(call: ApplicationCall): HttpStatusCode? {
        val headers = call.request.headers
        if (closed.get() || authority.isEmpty() || headers.getAll("Host") != listOf(authority)) return HttpStatusCode.Forbidden
        val tokens = headers.getAll("Cookie").orEmpty().flatMap { it.split(';') }
            .map(String::trim).filter { it.startsWith("$COOKIE=") }
        if (tokens.size != 1 || !MessageDigest.isEqual(tokens[0].substringAfter('=').toByteArray(), session.toByteArray())) {
            return HttpStatusCode.Unauthorized
        }
        if (revoked.get()) return HttpStatusCode.Unauthorized
        val origins = headers.getAll("Origin")
        val hasSideEffects = call.request.httpMethod !in setOf(HttpMethod.Get, HttpMethod.Head, HttpMethod.Options)
        val upgrade = headers["Upgrade"].equals("websocket", ignoreCase = true)
        if ((origins != null || hasSideEffects || upgrade) && origins != listOf(origin)) return HttpStatusCode.Forbidden
        if (headers["Sec-Fetch-Site"].equals("cross-site", ignoreCase = true)) return HttpStatusCode.Forbidden
        val path = decodedPath(call.request.uri) ?: return HttpStatusCode.BadRequest
        if (path.startsWith("/api/") && !isHubPath(path)) return HttpStatusCode.NotFound
        // Administrative and extension loopback callbacks are separate sign-in surfaces on a hub. In particular an
        // ADB reverse must never turn an ordinary paired Web client into the Mac's local CLI.
        if (path.startsWith("/api/v1/admin/") || path.startsWith("/api/v1/auth/extension-loopback/")) return HttpStatusCode.Forbidden
        // Browser bootstrap exchanges its seed for a durable device id. This is already a paired WebView.
        // Listing devices, revocation and explicitly approving another device's pending pairing remain available.
        if (call.request.httpMethod == HttpMethod.Post && path.trimEnd('/') in BROWSER_SIGNIN_ROUTES) return HttpStatusCode.Forbidden
        if (upgrade && !isHubPath(path)) return HttpStatusCode.NotFound
        return null
    }

    private fun target(call: ApplicationCall): HttpUrl? {
        val uri = call.request.uri
        if (decodedPath(uri)?.let(::isHubPath) != true || !isHubPath(uri.substringBefore('?'))) return null
        val query = withoutBrowserToken(uri.substringAfter('?', ""))
        return base.hubUrl(uri.substringBefore('?') + (query?.let { "?$it" } ?: ""))
    }

    private fun upstream(call: ApplicationCall, url: HttpUrl): Request.Builder {
        val builder = Request.Builder().url(url)
        for ((name, values) in call.request.headers.entries()) {
            if (name.lowercase() in REQUEST_HEADERS) {
                for (value in values) builder.addHeader(name, value)
            }
        }
        val client = ProtocolCompatibility.clientHeaders.firstNotNullOfOrNull { call.request.headers[it] } ?: "web/1"
        builder.tag(WebHeaders::class.java, WebHeaders(client, call.request.headers["Accept-Language"]))
        builder.header("Authorization", "Bearer ${access.bearerToken}")
        if (call.request.headers["Origin"] != null) builder.header("Origin", base.newBuilder().encodedPath("/").build().toString().trimEnd('/'))
        return builder
    }

    private suspend fun serveAsset(call: ApplicationCall, path: String) {
        if (call.request.httpMethod !in setOf(HttpMethod.Get, HttpMethod.Head)) return call.respond(HttpStatusCode.MethodNotAllowed)
        val asset = withContext(Dispatchers.IO) { assets.open(path) } ?: return call.respond(HttpStatusCode.NotFound)
        val contentType = ContentType.parse(asset.contentType)
        call.response.headers.append("Cache-Control", if (path.startsWith("/assets/")) "private, max-age=31536000, immutable" else "no-cache")
        call.response.headers.append("X-Content-Type-Options", "nosniff")
        call.response.headers.append("Referrer-Policy", "no-referrer")
        if (path.startsWith("/assets/html-runtime.worker-") && path.endsWith(".js") && '/' !in path.removePrefix("/assets/")) {
            // Same policy as the hub's web handler: assistant-supplied HTML card programs have no network access.
            call.response.headers.append("Content-Security-Policy", "default-src 'none'; script-src 'wasm-unsafe-eval'")
        }
        asset.stream.use { stream ->
            if (call.request.httpMethod == HttpMethod.Head) {
                call.respondEmpty(HttpStatusCode.OK, contentType, asset.length)
            } else {
                call.respondOutputStream(contentType, HttpStatusCode.OK, asset.length) {
                    withContext(Dispatchers.IO) { stream.copyTo(this@respondOutputStream) }
                }
            }
        }
    }

    private suspend fun serveDrafts(call: ApplicationCall) {
        call.response.headers.append("Cache-Control", "no-store")
        call.response.headers.append("X-Content-Type-Options", "nosniff")
        val store = drafts ?: return call.respond(HttpStatusCode.NotFound)
        try {
            when (call.request.httpMethod) {
                HttpMethod.Get -> call.respondText(withContext(Dispatchers.IO) { store.snapshot() }, ContentType.Application.Json)
                HttpMethod.Post -> {
                    if (call.request.headers["Content-Type"]?.substringBefore(';')?.trim()?.lowercase() != "application/json") {
                        return call.respond(HttpStatusCode.UnsupportedMediaType)
                    }
                    if ((call.request.contentLength() ?: 0L) > HubWebDrafts.MAX_BODY_BYTES) {
                        return call.respond(HttpStatusCode.PayloadTooLarge)
                    }
                    val input = call.receiveChannel()
                    val bytes = withContext(Dispatchers.IO) {
                        input.toInputStream().use { it.readNBytes(HubWebDrafts.MAX_BODY_BYTES + 1) }
                    }
                    if (bytes.size > HubWebDrafts.MAX_BODY_BYTES) return call.respond(HttpStatusCode.PayloadTooLarge)
                    withContext(Dispatchers.IO) { store.applyChange(bytes.toString(Charsets.UTF_8)) }
                    call.respond(HttpStatusCode.NoContent)
                }
                else -> call.respond(HttpStatusCode.MethodNotAllowed)
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: IllegalArgumentException) {
            call.respond(HttpStatusCode.BadRequest)
        } catch (_: Exception) {
            call.respond(HttpStatusCode.ServiceUnavailable)
        }
    }

    private suspend fun relayHttp(call: ApplicationCall, url: HttpUrl) {
        val method = call.request.httpMethod.value
        if (method !in METHODS) return call.respond(HttpStatusCode.MethodNotAllowed)
        val hasBody = method in setOf("POST", "PUT", "PATCH") || (method == "DELETE" &&
            (call.request.contentLength() != null || call.request.headers["Transfer-Encoding"] != null))
        val body = if (hasBody) {
            val channel = call.receiveChannel()
            object : RequestBody() {
                override fun contentType() = call.request.headers["Content-Type"]?.toMediaTypeOrNull()
                override fun contentLength() = call.request.contentLength() ?: -1L
                override fun isOneShot() = true
                override fun writeTo(sink: BufferedSink) {
                    channel.toInputStream().source().use { sink.writeAll(it) }
                }
            }
        } else null
        val outgoing = http.newCall(upstream(call, url).method(method, body).build())
        val response = try {
            outgoing.awaitResponse(buffered = false)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            return call.respond(HttpStatusCode.BadGateway)
        }
        try {
            response.use {
                // These two device-identity reads are served by the hub itself. A manager or extension's
                // unrelated 401, or a broken link, must not retire a valid window or its local drafts.
                if (method == "GET" && it.code == 401 && base.hubPath(url) in setOf("/api/v1/machines", "/api/v1/auth/tokens")) {
                    revoked.set(true)
                }
                it.headers.forEach { (name, value) ->
                    if (name.lowercase() in RESPONSE_HEADERS) {
                        call.response.headers.append(name, value)
                    }
                }
                val location = it.header("Location")
                if (location != null) {
                    // Same-hub redirects re-enter this gateway. A third-party location never inherits its identity.
                    val next = url.resolve(location)?.takeIf { redirect -> base.hubPath(redirect) != null }
                        ?: base.hubResolve(location)
                        ?: return call.respond(HttpStatusCode.BadGateway)
                    val path = base.hubPath(next) ?: return call.respond(HttpStatusCode.BadGateway)
                    val query = withoutBrowserToken(next.encodedQuery.orEmpty())
                    call.response.headers.append("Location", path + (query?.let { "?$it" } ?: ""))
                }
                val status = HttpStatusCode.fromValue(it.code)
                val input = it.body
                val type = input?.contentType()?.toString()?.let(ContentType::parse)
                val size = it.header("Content-Length")?.toLongOrNull()?.takeIf { n -> n >= 0 }
                if (method == "HEAD" || it.code == 204 || it.code == 304 || input == null) {
                    call.respondEmpty(status, type, if (method == "HEAD") size else null)
                } else {
                    call.respondOutputStream(type, status, input.contentLength().takeIf { n -> n >= 0 }) {
                        withContext(Dispatchers.IO) {
                            val stream = input.byteStream()
                            if (type?.contentSubtype in setOf("event-stream", "x-ndjson", "json-seq")) {
                                // The next event may be minutes away. Flush a short event as soon as the hub sends it.
                                val buffer = ByteArray(DEFAULT_BUFFER_SIZE)
                                while (true) {
                                    val size = stream.read(buffer)
                                    if (size == -1) break
                                    write(buffer, 0, size)
                                    flush()
                                }
                            } else {
                                stream.copyTo(this@respondOutputStream)
                            }
                        }
                    }
                }
            }
        } finally {
            outgoing.cancel()
        }
    }

    private suspend fun relaySocket(client: DefaultWebSocketServerSession, request: Request) = coroutineScope {
        val received = Channel<Frame>(8)
        val ended = CompletableDeferred<CloseReason>()
        val connected = CompletableDeferred<Unit>()
        fun finish(code: Int, reason: String) {
            ended.complete(CloseReason(code.toShort(), reason))
            received.close()
            connected.complete(Unit)
        }
        val socket = http.newWebSocket(request, object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) { connected.complete(Unit) }
            // OkHttp's reader is dedicated to this connection. Backpressure here preserves terminal bytes and video
            // frames without growing an unbounded message queue when the headset cannot draw fast enough.
            private fun forward(frame: Frame) {
                runBlocking { runCatching { received.send(frame) } }
            }
            override fun onMessage(webSocket: WebSocket, text: String) = forward(Frame.Text(text))
            override fun onMessage(webSocket: WebSocket, bytes: ByteString) = forward(Frame.Binary(true, bytes.toByteArray()))
            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                val reply = sendableCode(code)
                webSocket.close(reply, reason)
                finish(reply, reason)
            }
            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) = finish(code, reason)
            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                finish(if (response?.code in setOf(401, 403)) 1008 else 1011, "Hub connection closed")
            }
        })
        try {
            connected.await()
            val sending = launch {
                for (frame in client.incoming) {
                    val sent = when (frame) {
                        is Frame.Text -> socket.send(frame.readText())
                        is Frame.Binary -> socket.send(frame.data.toByteString())
                        else -> true
                    }
                    if (!sent) break
                }
                val reason = client.closeReason.await() ?: CloseReason(1000, "")
                val code = sendableCode(reason.code.toInt())
                socket.close(code, reason.message)
                finish(code, reason.message)
            }
            try {
                for (frame in received) client.send(frame)
                client.close(ended.await())
            } finally {
                sending.cancel()
            }
        } finally {
            received.cancel()
            socket.cancel()
        }
    }

    override fun close() {
        if (!closed.compareAndSet(false, true)) return
        transport.close()
        server.stop(0, 500)
    }

    companion object {
        private const val COOKIE = "persona-workspace"
        private val BROWSER_SIGNIN_ROUTES = setOf(
            "/api/v1/auth/tokens",
            "/api/v1/auth/browser-login/start", "/api/v1/auth/browser-login/poll", "/api/v1/auth/browser-login/confirm",
            "/api/v1/auth/password/start", "/api/v1/auth/password/finish", "/api/v1/auth/password/exchange",
        )
        private val REQUEST_HEADERS = setOf("accept", "cache-control", "content-encoding", "if-match", "if-none-match",
            "if-modified-since", "if-unmodified-since", "if-range", "range", "last-event-id", "idempotency-key",
            "x-persona-client-instance", "x-persona-features", "x-persona-interaction-created-at", "x-persona-manager",
            "x-persona-web-shell") + ProtocolCompatibility.operationHeaders.map(String::lowercase)
        private val RESPONSE_HEADERS = setOf("accept-ranges", "cache-control", "content-disposition", "content-encoding",
            "content-language", "content-range", "content-security-policy", "cross-origin-resource-policy", "etag", "expires",
            "last-modified", "link", "referrer-policy", "retry-after", "vary", "x-content-type-options", "x-frame-options",
            "x-request-id", "x-persona-auth-refused", "x-persona-tasks-revision", "x-persona-todos-revision", "x-persona-computer-apps-owner")
        private val METHODS = setOf("GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS")

        /** Must be opened off the UI thread. The actual socket port is known before native code seeds the WebView. */
        fun open(access: HubWebAccess, assets: HubWebAssets, drafts: HubWebDrafts? = null): HubWebGateway {
            val uri = URI(access.hubUrl)
            val base = requireNotNull(PairingInputParser.normalizedHubTransport(uri)).toHttpUrl()
            require(base.query == null && base.fragment == null && access.bearerToken.isNotBlank())
            require(!base.isHttps || access.systemTrusted || !access.hubFingerprint.isNullOrBlank())
            val transport = HubHttpClient(
                hubId = null, fingerprint = access.hubFingerprint, version = "spacepro",
                systemOrigins = if (base.isHttps && access.systemTrusted) setOf("${base.host}:${base.port}") else emptySet(),
                socketFactory = if (PairingInputParser.isLoopbackUrl(base.toString())) LoopbackHubSockets else SocketFactory.getDefault(),
            )
            val gateway = HubWebGateway(access, assets, base, transport, drafts)
            try {
                gateway.server.start(wait = false)
                val port = runBlocking { gateway.server.engine.resolvedConnectors().single().port }
                gateway.authority = "${gateway.host}:$port"
                return gateway
            } catch (failure: Throwable) {
                gateway.close()
                throw failure
            }
        }

        private fun decodedPath(raw: String): String? {
            if (!raw.startsWith('/') || raw.startsWith("//") || '#' in raw) return null
            val path = runCatching { URI(raw).path }.getOrNull() ?: return null
            if ('\\' in path || "//" in path || path.any { it.code < 32 || it.code == 127 } ||
                path.split('/').any { it == ".." || it == "." }) return null
            return path
        }

        private fun withoutBrowserToken(query: String): String? = query.split('&')
            .filterNot { URLDecoder.decode(it.substringBefore('='), Charsets.UTF_8.name()).equals("token", ignoreCase = true) }
            .joinToString("&").ifEmpty { null }

        private fun sendableCode(code: Int): Int =
            if (code in 1000..1003 || code in 1007..1014 || code in 3000..4999) code else 1000

        private fun isHubPath(path: String) = path.startsWith("/api/v1/") || path.startsWith("/ws/ports/")
    }
}

private suspend fun ApplicationCall.respondEmpty(statusCode: HttpStatusCode, type: ContentType?, size: Long?) {
    respond(object : OutgoingContent.NoContent() {
        override val status = statusCode
        override val contentType = type
        override val contentLength = size
    })
}
