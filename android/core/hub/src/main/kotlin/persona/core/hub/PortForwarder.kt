package persona.core.hub

import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.net.Socket
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okio.ByteString
import okio.ByteString.Companion.toByteString

/**
 * A machine's port on the phone's loopback (docs/operations/ports.md "Forwarding", iOS `PortForwarder`): the app listens on 127.0.0.1
 * and ::1 at the same port number when it is free (another one when not), and each connection the in-app browser makes
 * there becomes one WebSocket to the hub (`…/ports/{port}/connect`, the device token) carrying its bytes to the port on
 * the machine. The page loads from http://localhost:<port>/ exactly as on the machine: its absolute paths, its own
 * WebSocket (HMR), redirects and cookies need nothing rewritten. Only loopback is bound: nothing on the LAN reaches it.
 *
 * [connect] gives the hub's base URL and the token for each new connection (the live route, so a network change is
 * followed); listeners and their connections last until [close], and one found closed is opened again when next asked for.
 */
class PortForwarder internal constructor(
    private val client: OkHttpClient,
    private val connect: () -> Pair<HttpUrl, String>,
    private val startReader: (Runnable) -> Unit,
) {
    constructor(
        client: OkHttpClient,
        connect: () -> Pair<HttpUrl, String>,
    ) : this(
        client = client,
        connect = connect,
        startReader = { task -> Thread(task, "port-pump").apply { isDaemon = true }.start() },
    )

    data class Key(val machineId: String, val port: Int)

    private val forwards = ConcurrentHashMap<Key, Forward>()
    private val pumps = ConcurrentHashMap.newKeySet<Pump>()
    private val sockets = client.newBuilder().readTimeout(0, java.util.concurrent.TimeUnit.MILLISECONDS).build()

    internal fun activePumpCount(): Int = pumps.size

    /** The phone's port for a machine's port, listening from now on. */
    suspend fun localPort(key: Key): Int = withContext(Dispatchers.IO) {
        synchronized(forwards) {
            forwards[key]?.takeIf { it.open }?.let { return@withContext it.localPort }
            forwards.remove(key)?.close()
            val taken = forwards.values.map { it.localPort }.toSet()
            val forward = Forward(key, if (key.port in taken) 0 else key.port)
            forwards[key] = forward
            forward.localPort
        }
    }

    /** Which machine port a page on the phone's loopback is (the sheet names it). */
    fun keyOf(localPort: Int): Key? = forwards.values.firstOrNull { it.localPort == localPort && it.open }?.key

    /** Frees every port (the next pairing binds the same numbers) and ends the connections through them; never throws. */
    fun close() {
        synchronized(forwards) {
            forwards.values.forEach { it.close() }
            forwards.clear()
        }
        pumps.toList().forEach { it.cancel() }
    }

    /** The hub's WebSocket for one connection to [key]. */
    internal fun connectRequest(key: Key): Request {
        val (base, token) = connect()
        // After the hub URL's own path, as every route (a hub behind a path prefix keeps it).
        val url = base.newBuilder().addPathSegments("api/v1/machines").addPathSegment(key.machineId)
            .addPathSegment("ports").addPathSegment(key.port.toString()).addPathSegment("connect").build()
        return Request.Builder().url(url)
            .header("Authorization", "Bearer $token")
            .header("Sec-WebSocket-Protocol", "$HALF_CLOSE_SUBPROTOCOL, binary")
            .build()
    }

    /** One forwarded port: its two listeners and the connections through them. */
    private inner class Forward(val key: Key, preferred: Int) {
        private val listeners = mutableListOf<ServerSocket>()
        private val acceptors = mutableListOf<Thread>()
        val localPort: Int
        val open: Boolean get() = listeners.isNotEmpty() && listeners.none { it.isClosed }

        init {
            val v4 = try { bind(LOOPBACK_V4, preferred) } catch (e: IOException) {
                if (preferred == 0) throw e else bind(LOOPBACK_V4, 0) // taken on the phone: another number
            }
            localPort = v4.localPort
            listeners += v4
            // localhost resolves to ::1 first; without it the WebView falls back to 127.0.0.1.
            runCatching { bind(LOOPBACK_V6, localPort) }.getOrNull()?.let(listeners::add)
            listeners.forEach { server ->
                acceptors += Thread({ accept(server) }, "port-${key.port}-accept").apply { isDaemon = true; start() }
            }
        }

        private fun bind(host: InetAddress, port: Int) = ServerSocket().apply {
            reuseAddress = true
            bind(InetSocketAddress(host, port), 50)
        }

        private fun accept(server: ServerSocket) {
            while (!server.isClosed) {
                val conn = try { server.accept() } catch (_: IOException) { break }
                runCatching { Pump(conn, connectRequest(key)).start() }.onFailure { val _ = runCatching { conn.close() } }
            }
        }

        /**
         * Closes the listeners and waits for their accept threads to end. Closing a socket a thread is blocked accepting
         * on only wakes that thread; the port is released once it leaves accept, so returning earlier let the next
         * pairing's forwarder find the number still taken and bind another one (#3483) whenever the CPU was busy.
         */
        fun close() {
            listeners.forEach { val _ = runCatching { it.close() } }
            listeners.clear()
            val deadline = System.nanoTime() + CLOSE_WAIT_NANOS
            acceptors.filter { it !== Thread.currentThread() }.forEach { thread ->
                val left = (deadline - System.nanoTime()) / 1_000_000
                if (left > 0) { val _ = runCatching { thread.join(left) } }
            }
            acceptors.clear()
        }
    }

    /**
     * One browser connection and its WebSocket to the hub. Bytes from the machine are written to the browser on
     * OkHttp's reader thread, so a slow browser holds the reads; bytes from the browser are read only while the
     * socket's send queue is short, so a slow hub holds the browser. Neither side piles up in memory.
     */
    internal inner class Pump(private val conn: Socket, private val request: Request) : WebSocketListener() {
        private val done = AtomicBoolean(false)
        internal val localEof = AtomicBoolean(false)
        internal val remoteEof = AtomicBoolean(false)
        @Volatile private var output: OutputStream? = null
        @Volatile private var socket: WebSocket? = null
        @Volatile private var halfClose = false

        fun start() {
            conn.tcpNoDelay = true
            output = conn.getOutputStream()
            pumps += this
            socket = sockets.newWebSocket(request, this)
        }

        internal fun registerForTest() {
            pumps += this
        }

        fun cancel() { val _ = runCatching { socket?.cancel() }; finish() }

        override fun onOpen(webSocket: WebSocket, response: Response) {
            if (done.get()) {
                webSocket.cancel()
                return
            }
            halfClose = response.header("Sec-WebSocket-Protocol")
                ?.trim()
                ?.equals(HALF_CLOSE_SUBPROTOCOL, ignoreCase = true) == true
            startReader(Runnable { readLocal(webSocket) })
        }

        private fun readLocal(ws: WebSocket) {
            if (done.get()) return
            val buffer = ByteArray(CHUNK)
            var sawEof = false
            var failed = false
            try {
                // Resolve getInputStream() inside the protected try block so an early abort closing conn
                // cannot escape as an uncaught SocketException on the reader thread.
                val input: InputStream = conn.getInputStream()
                while (!done.get()) {
                    while (ws.queueSize() > MAX_QUEUED && !done.get()) Thread.sleep(5)
                    if (done.get()) return
                    val n = input.read(buffer)
                    if (n < 0) {
                        sawEof = true
                        break
                    }
                    if (n > 0 && !ws.send(buffer.toByteString(0, n))) {
                        failed = true
                        break
                    }
                }
            } catch (_: IOException) {
                failed = true
            } catch (_: InterruptedException) {
                failed = true
            }
            if (done.get()) return
            if (!halfClose) {
                // Legacy hub/node: signal end with a full WebSocket close.
                val _ = ws.close(1000, null)
                return
            }
            if (!sawEof || failed) {
                abort(ws)
                return
            }
            // Negotiated half-close (#9418): notify upstream of local write-EOF and keep the WebSocket open
            // until the reverse direction finishes delivering its response and sends its own EOF.
            if (!ws.send(HALF_CLOSE_EOF_MESSAGE)) {
                abort(ws)
                return
            }
            localEof.set(true)
            if (remoteEof.get()) {
                val _ = ws.close(1000, null)
                finish()
            }
        }

        override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
            if (halfClose && remoteEof.get()) {
                abort(webSocket)
                return
            }
            write(webSocket) { bytes.write(it) }
        }

        override fun onMessage(webSocket: WebSocket, text: String) {
            if (!halfClose) {
                write(webSocket) { it.write(text.toByteArray()) }
                return
            }
            if (!isHalfCloseEof(text) || remoteEof.get()) {
                // Protocol violation: invalid control frame, oversized frame, or duplicate EOF aborts immediately.
                abort(webSocket)
                return
            }
            try {
                conn.shutdownOutput()
            } catch (_: IOException) {
                abort(webSocket)
                return
            }
            remoteEof.set(true)
            if (localEof.get()) {
                val _ = webSocket.close(1000, null)
                finish()
            }
        }

        private inline fun write(webSocket: WebSocket, block: (OutputStream) -> Unit) {
            try {
                val out = output ?: conn.getOutputStream().also { output = it }
                block(out)
                out.flush()
            } catch (_: IOException) {
                abort(webSocket)
            }
        }

        private fun abort(webSocket: WebSocket) {
            webSocket.cancel()
            finish()
        }

        // The machine's side ended: what it sent is already written, then the browser sees the end.
        override fun onClosing(webSocket: WebSocket, code: Int, reason: String) { val _ = webSocket.close(1000, null); finish() }
        override fun onClosed(webSocket: WebSocket, code: Int, reason: String) = finish()
        override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) = finish()

        private fun finish() {
            if (done.compareAndSet(false, true)) { pumps -= this; val _ = runCatching { conn.close() } }
        }
    }

    internal companion object {
        val LOOPBACK_V4: InetAddress = InetAddress.getByAddress("localhost", byteArrayOf(127, 0, 0, 1))
        val LOOPBACK_V6: InetAddress = InetAddress.getByAddress("localhost", ByteArray(16).also { it[15] = 1 })
        const val CHUNK = 64 * 1024
        /** Unsent bytes a connection may queue before it stops reading from the browser. */
        const val MAX_QUEUED = 512L * 1024
        /** How long close waits for the accept threads to leave, so their ports are free again. */
        const val CLOSE_WAIT_NANOS = 1_000_000_000L
        const val HALF_CLOSE_SUBPROTOCOL = "persona-port-halfclose.1"
        const val HALF_CLOSE_EOF_MESSAGE = """{"t":"eof"}"""
        const val HALF_CLOSE_CONTROL_MAX_BYTES = 256

        /**
         * Validates the strict single-member JSON object `{"t":"eof"}` within [HALF_CLOSE_CONTROL_MAX_BYTES] UTF-8
         * bytes (`spec/fixtures/port-halfclose/control_frames.json`), matching the hub's `parsePortControlEOF`.
         */
        internal fun isHalfCloseEof(text: String): Boolean {
            if (text.toByteArray(Charsets.UTF_8).size > HALF_CLOSE_CONTROL_MAX_BYTES) return false
            val p = StrictControlParser(text)
            p.skipWs()
            if (!p.consume('{')) return false
            p.skipWs()
            if (p.readString() != "t") return false
            p.skipWs()
            if (!p.consume(':')) return false
            p.skipWs()
            if (p.readString() != "eof") return false
            p.skipWs()
            if (!p.consume('}')) return false
            p.skipWs()
            return p.atEnd()
        }

        private class StrictControlParser(private val s: String) {
            private var i = 0

            fun atEnd(): Boolean = i == s.length

            fun skipWs() {
                while (i < s.length && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n')) {
                    i++
                }
            }

            fun consume(ch: Char): Boolean {
                if (i >= s.length || s[i] != ch) return false
                i++
                return true
            }

            fun readString(): String? {
                if (!consume('"')) return null
                val out = StringBuilder()
                while (i < s.length) {
                    val c = s[i++]
                    when {
                        c == '"' -> return out.toString()
                        c < ' ' -> return null // RFC 8259 forbids unescaped control characters
                        c == '\\' -> {
                            if (i >= s.length) return null
                            when (val esc = s[i++]) {
                                '"', '\\', '/' -> out.append(esc)
                                'b' -> out.append('\b')
                                'f' -> out.append('\u000C')
                                'n' -> out.append('\n')
                                'r' -> out.append('\r')
                                't' -> out.append('\t')
                                'u' -> {
                                    if (i + 4 > s.length) return null
                                    // Require strict ASCII hex digits [0-9a-fA-F]; reject leading +/- or non-ASCII digits.
                                    var code = 0
                                    repeat(4) {
                                        val h = s[i++]
                                        val digit = when (h) {
                                            in '0'..'9' -> h - '0'
                                            in 'a'..'f' -> h - 'a' + 10
                                            in 'A'..'F' -> h - 'A' + 10
                                            else -> return null
                                        }
                                        code = (code shl 4) or digit
                                    }
                                    out.append(code.toChar())
                                }
                                else -> return null
                            }
                        }
                        else -> out.append(c)
                    }
                }
                return null
            }
        }
    }
}
