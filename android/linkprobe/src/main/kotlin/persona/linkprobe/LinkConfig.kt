package persona.linkprobe

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.put
import java.net.URI
import java.net.URLDecoder

/** A paired link: the credential opens only this machine's link on the hub (docs/operations/link.md "Credentials"). */
data class LinkConfig(
    val machine: String,
    val token: String,
    val endpoints: List<String>,
    /** SPKI pins of the hub; empty: its certificate is checked against the system CAs. */
    val pins: List<String> = emptyList(),
    val hubName: String = "",
) {
    // Never the credential: this can end up in a log or a crash report.
    override fun toString() = "LinkConfig(machine=$machine)"

    fun encode(): String = buildJsonObject {
        put("machine", machine)
        put("token", token)
        put("hub_name", hubName)
        put("endpoints", JsonArray(endpoints.map(::JsonPrimitive)))
        put("pins", JsonArray(pins.map(::JsonPrimitive)))
    }.toString()

    companion object {
        fun decode(text: String): LinkConfig {
            val o = Json.parseToJsonElement(text) as JsonObject
            return LinkConfig(o.text("machine"), o.text("token"), o.texts("endpoints"), o.texts("pins"), o.text("hub_name"))
        }
    }
}

/** A one-time pairing link (`persona://link?…`) before it is traded for a credential. */
class PairLink private constructor(val machine: String, val code: String, val endpoints: List<String>, val pins: List<String>) {
    companion object {
        /** Null for anything but a computer's pairing link with an HTTPS address. */
        fun parse(raw: String): PairLink? {
            // People paste the whole install command: take the link out of it.
            val link = Regex("persona://link\\?[^\\s'\"]+").find(raw)?.value ?: return null
            val query = link.substringAfter('?').split('&').map {
                it.substringBefore('=') to runCatching { URLDecoder.decode(it.substringAfter('=', ""), "UTF-8") }.getOrDefault("")
            }
            fun first(key: String) = query.firstOrNull { it.first == key }?.second.orEmpty().trim()
            val pin = first("fp")
            val base = first("url")
            val main = if (pin.isEmpty()) base else {
                // With a pin, `url` only names the host; `tls` is the hub's own TLS port.
                val host = runCatching { URI(base).host }.getOrNull() ?: return null
                val port = first("tls").toIntOrNull() ?: return null
                "https://$host:$port"
            }
            val endpoints = (listOf(main) + query.filter { it.first == "alt" }.map { it.second })
                .map { it.trimEnd('/') }.filter { it.startsWith("https://") }.distinct()
            val machine = first("machine")
            val code = first("token")
            if (machine.isEmpty() || code.isEmpty() || endpoints.isEmpty()) return null
            return PairLink(machine, code, endpoints, listOf(pin, first("fp_next")).filter { pin.isNotEmpty() && it.isNotEmpty() })
        }
    }
}

internal fun JsonObject.text(key: String): String = (this[key] as? JsonPrimitive)?.contentOrNull.orEmpty()

internal fun JsonObject.texts(key: String): List<String> =
    (this[key] as? JsonArray).orEmpty().mapNotNull { (it as? JsonPrimitive)?.contentOrNull }
