package persona.linkprobe

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import java.io.ByteArrayOutputStream

/**
 * The smallest node a manager can drive (server/internal/nodeproto `Required`): it says what it is and that it has no
 * sessions. Every other call is refused, so the hub can run nothing on the phone.
 */
class NodeResponder(private val hostname: String, private val arch: String, private val machineUid: String) {
    /** The answer to one JSON line, or null when it asks for none (an event, a reply, not JSON). */
    fun answer(line: String): String? {
        val request = runCatching { Json.parseToJsonElement(line) as? JsonObject }.getOrNull() ?: return null
        val id = request.text("id")
        val method = request.text("method")
        if (id.isEmpty() || method.isEmpty()) return null
        val result: JsonElement? = when (method) {
            "ping" -> JsonObject(emptyMap())
            "node.info" -> info()
            "sessions.list" -> buildJsonObject { put("sessions", JsonArray(emptyList())) }
            else -> null
        }
        return buildJsonObject {
            put("id", id)
            if (result != null) put("result", result) else put("error", buildJsonObject {
                put("message", "unknown method $method")
                put("code", "unsupported")
            })
        }.toString()
    }

    private fun info() = buildJsonObject {
        put("protocol", 2)
        put("protocol_min", 1)
        put("capabilities", JsonArray(listOf(JsonPrimitive("sessions"))))
        put("node_update", false)
        put("node_update_reason", "updated with its app")
        put("hostname", hostname)
        put("os", "android")
        put("arch", arch)
        put("home", "")
        put("herdr_version", "")
        put("claude_version", "")
        put("version", "dev") // no node build is published for Android: "dev" keeps the hub from offering a redeploy
        put("machine_uid", machineUid)
    }
}

/** Splits a byte stream into lines; [accept] returns false once a line is over [limit]. */
internal class LineBuffer(private val limit: Int = 1 shl 20, private val line: (String) -> Unit) {
    private val held = ByteArrayOutputStream()

    fun accept(bytes: ByteArray): Boolean {
        var from = 0
        for (i in bytes.indices) if (bytes[i] == '\n'.code.toByte()) {
            if (held.size() + i - from > limit) return false
            held.write(bytes, from, i - from)
            line(held.toString("UTF-8"))
            held.reset()
            from = i + 1
        }
        if (held.size() + bytes.size - from > limit) return false
        held.write(bytes, from, bytes.size - from)
        return true
    }
}
